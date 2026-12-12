package server

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNewDeveloperInstructionsKeepsSmallFilesWhole(t *testing.T) {
	in := newDeveloperInstructions("at", "AGENTS.md", "\n# Rules\n\nRun go test.\n\n", 0, false)
	if in == nil || in.Content != "# Rules\n\nRun go test." || in.Truncated || in.Size != int64(len("\n# Rules\n\nRun go test.\n\n")) {
		t.Fatalf("got %+v", in)
	}
	if newDeveloperInstructions("at", "AGENTS.md", "  \n\t", 4, false) != nil {
		t.Fatal("an empty file adds no section")
	}
}

func TestNewDeveloperInstructionsCutsLargeFilesOnALine(t *testing.T) {
	line := strings.Repeat("ş", 40) + "\n" // multi-byte, so a byte cut could split a rune
	content := strings.Repeat(line, developerInstructionsMaxBytes/len(line)+50)
	in := newDeveloperInstructions("at", "AGENTS.md", content, int64(len(content)), false)
	if in == nil || !in.Truncated {
		t.Fatalf("want a truncated section, got %+v", in)
	}
	if len(in.Content) > developerInstructionsMaxBytes || !utf8.ValidString(in.Content) {
		t.Fatalf("content is %d bytes, valid UTF-8 %v", len(in.Content), utf8.ValidString(in.Content))
	}
	if !strings.HasSuffix(in.Content, strings.TrimSuffix(line, "\n")) {
		t.Fatal("the cut should end on a whole line")
	}
	if in.Size != int64(len(content)) {
		t.Fatalf("size = %d, want the whole file's", in.Size)
	}
}

func TestNewDeveloperInstructionsMarksFilesAboveTheReadLimit(t *testing.T) {
	// The read helper returns no content for files above its own limit.
	in := newDeveloperInstructions("at", "AGENTS.md", "", 5<<20, true)
	if in == nil || !in.Truncated || in.Content != "" {
		t.Fatalf("got %+v", in)
	}
	if !strings.Contains(developerInstructionsPrompt(in), "only the beginning is shown") {
		t.Fatal("the prompt must say the file was not included in full")
	}
}

func TestDeveloperInstructionsPrompt(t *testing.T) {
	if developerInstructionsPrompt(nil) != "" {
		t.Fatal("no file, no section")
	}
	prompt := developerInstructionsPrompt(&developerInstructions{Project: "at", Path: "CLAUDE.md", Content: "Use pnpm.", Size: 9})
	for _, want := range []string{"## Project instructions (at/CLAUDE.md)", "<project_instructions>\nUse pnpm.\n</project_instructions>", "Follow it unless the user says otherwise"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt %q lacks %q", prompt, want)
		}
	}
	if strings.Contains(prompt, "only the beginning") {
		t.Fatal("a whole file is not described as cut")
	}
}

func TestDeveloperInstructionFilesPreferAgentsMD(t *testing.T) {
	if len(developerInstructionFiles) != 2 || developerInstructionFiles[0] != "AGENTS.md" || developerInstructionFiles[1] != "CLAUDE.md" {
		t.Fatalf("order = %v; AGENTS.md wins over CLAUDE.md, as in OpenCode", developerInstructionFiles)
	}
}
