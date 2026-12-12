package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// Project instructions. A project's AGENTS.md (or, without one, CLAUDE.md)
// at its root is the guidance its authors keep for coding agents: build and
// test commands, conventions, what not to touch. OpenCode and Claude Code
// read it on their own; here it is added to the system prompt whenever a
// conversation (Chats, a background run or a channel thread) works on a
// project of the Developer Space, so the model starts with it instead of
// having to think of opening it.
//
// The file is read from the person's own container under their execution
// identity, like every dev_* call, and only from the project root. A large
// file is cut at developerInstructionsMaxBytes; the prompt then says so and
// where to read the rest, rather than spending the context window on it.

// developerInstructionFiles are tried in order; the first that exists wins.
var developerInstructionFiles = []string{"AGENTS.md", "CLAUDE.md"}

// developerInstructionsMaxBytes bounds what is put into every request.
const developerInstructionsMaxBytes = 32 << 10

// developerInstructionsTimeout keeps a slow or stuck container from holding
// up the start of a turn: instructions are helpful, never required.
const developerInstructionsTimeout = 5 * time.Second

// developerInstructions is a project's instruction file as offered to a model.
type developerInstructions struct {
	Project   string `json:"project"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
	// Size is the whole file's size in bytes, so a cut can be described.
	Size int64 `json:"size"`
}

// readDeveloperInstructions returns the project's instruction file, or nil
// when there is no project, no file, or the space cannot be read right now.
// Nothing is reported for those: a project without AGENTS.md is the normal
// case, and a stopped space is already explained by the dev_* tools.
func (s *Server) readDeveloperInstructions(ctx context.Context, project string) *developerInstructions {
	project = strings.TrimSpace(project)
	if project == "" || s.containerManager == nil {
		return nil
	}
	if enabled, err := s.isFeatureEnabled(ctx, service.FeatureDeveloperSpaces); err != nil || !enabled {
		return nil
	}
	project, err := developerToolProject(map[string]any{"project": project}, "")
	if err != nil || project == "" {
		return nil
	}
	h, ctx, err := s.openDeveloperRuntime(ctx, false)
	if err != nil || h.space.Status != service.DeveloperSpaceReady {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, developerInstructionsTimeout)
	defer cancel()
	for _, name := range developerInstructionFiles {
		raw, err := s.runDeveloperFS(ctx, h, nil, "read", project, name)
		if err != nil {
			var fsErr *developerFSError
			if errors.As(err, &fsErr) {
				continue // not found, or not a regular file inside the project
			}
			return nil // the container itself failed; do not try the next name
		}
		var file struct {
			Content  string `json:"content"`
			Binary   bool   `json:"binary"`
			TooLarge bool   `json:"too_large"`
			Size     int64  `json:"size"`
		}
		if json.Unmarshal(raw, &file) != nil || file.Binary {
			continue
		}
		return newDeveloperInstructions(project, name, file.Content, file.Size, file.TooLarge)
	}
	return nil
}

// newDeveloperInstructions trims and bounds a file's content. tooLarge marks
// a file above the read helper's own limit, which returns no content.
func newDeveloperInstructions(project, path, content string, size int64, tooLarge bool) *developerInstructions {
	if size <= 0 {
		size = int64(len(content))
	}
	out := &developerInstructions{Project: project, Path: path, Size: size, Truncated: tooLarge}
	if len(content) > developerInstructionsMaxBytes {
		cut := developerInstructionsMaxBytes
		// Prefer ending on a line, and never inside a UTF-8 sequence.
		if nl := strings.LastIndexByte(content[:cut], '\n'); nl > cut/2 {
			cut = nl
		}
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
		content = content[:cut]
		out.Truncated = true
	}
	out.Content = strings.TrimSpace(content)
	if out.Content == "" && !out.Truncated {
		return nil
	}
	return out
}

// developerInstructionsPrompt is the system-prompt section for the file.
func developerInstructionsPrompt(in *developerInstructions) string {
	if in == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Project instructions (%s/%s)\n", in.Project, in.Path)
	b.WriteString("The project's own guidance for coding agents. Follow it unless the user says otherwise.")
	if in.Truncated {
		fmt.Fprintf(&b, " The file is %d bytes; only the beginning is shown. Read the rest with dev_search or dev_read_file on %s when a task touches it.", in.Size, in.Path)
	}
	b.WriteString("\n\n<project_instructions>\n")
	b.WriteString(in.Content)
	b.WriteString("\n</project_instructions>")
	return b.String()
}
