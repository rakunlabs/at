package server

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Files an answer produces. Like a Chats skill run, a channel run gets its
// own directory as AT_WORK_DIR; what it leaves there is attached to the
// answer, so generated images, PDFs and audio reach the channel.

type channelRunFiles struct {
	dir string
}

const channelRunFilesPrompt = "\n\n## Files\nFiles you leave in your work directory (AT_WORK_DIR, the default place for relative paths) are attached to your answer when you finish, and every member can open them: at most %d files of %d MB. Generated images and audio are saved there for you. Leave only finished results there; keep temporary files in a hidden folder such as .tmp. In your answer refer to files by name only, never by path."

// startChannelRunFiles gives the run a directory for its results. The run
// works without one when it cannot be made.
func (s *Server) startChannelRunFiles(ctx context.Context) (context.Context, *channelRunFiles, string) {
	dir, _, err := chatRunWorkDir(ctx)
	if err != nil {
		slog.Warn("channel run: no work directory", "error", err)
		return ctx, nil, ""
	}
	ctx = workflow.ContextWithWorkDir(ctx, dir)
	ctx = contextWithChatInlineImageSink(ctx, newChatInlineImageSink(dir))
	return ctx, &channelRunFiles{dir: dir}, fmt.Sprintf(channelRunFilesPrompt, service.ChannelFilesPerMessage, service.ChannelFileMaxBytes>>20)
}

func (f *channelRunFiles) discard() {
	if f != nil {
		_ = os.RemoveAll(f.dir)
	}
}

// deliver uploads the run's files for its answer and returns the answer with
// server paths replaced by file names. What could not be attached is named
// in the answer instead of being dropped silently.
func (f *channelRunFiles) deliver(ctx context.Context, s *Server, channelID, answer string) (string, []service.ChannelAttachment) {
	if f == nil {
		return answer, nil
	}
	defer f.discard()
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok {
		return answer, nil
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return answer, nil
	}
	defer root.Close() //nolint:errcheck
	var names []string
	_ = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if name != "." && strings.HasPrefix(path.Base(name), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Symlinks could point anywhere; only files the run wrote count.
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil && info.Size() > 0 {
				names = append(names, name)
			}
		}
		return nil
	})
	var attached []service.ChannelAttachment
	var failed []string
	collected := chatArtifactCollection{dir: f.dir}
	reason := ""
	for _, name := range names {
		if len(attached) == service.ChannelFilesPerMessage {
			failed = append(failed, path.Base(name))
			reason = fmt.Sprintf("an answer carries at most %d files", service.ChannelFilesPerMessage)
			continue
		}
		data, err := readRootFile(root, name, service.ChannelFileMaxBytes)
		var file *service.ChannelAttachment
		if err == nil {
			file, err = s.storeChannelFile(ctx, actor.WorkspaceID, actor.UserID, channelID, path.Base(name), data)
		}
		if err != nil {
			slog.Warn("channel run: file not attached", "channel_id", channelID, "file", name, "error", err)
			failed = append(failed, path.Base(name))
			reason = channelFileFailure(err)
			continue
		}
		attached = append(attached, *file)
		collected.Artifacts = append(collected.Artifacts, chatArtifact{Name: file.Name, relPath: name})
	}
	answer = collected.rewriteText(answer)
	if len(failed) > 0 {
		shown := failed
		if len(shown) > 10 {
			shown = shown[:10]
		}
		answer = strings.TrimSpace(answer + fmt.Sprintf("\n\n*Not attached: %s (%s).*", strings.Join(shown, ", "), reason))
	}
	return answer, attached
}

func readRootFile(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, service.ChannelInvalid("files can be at most %d MiB", limit>>20)
	}
	return data, nil
}

// ─── Steps ───

// channelRunSteps records which tools an answer used and reports each one
// live. Arguments and results stay in the trace: they were read with one
// person's access, while every member sees the message.
type channelRunSteps struct {
	list    []service.ChannelRunStep
	open    map[string]int
	started map[string]time.Time
	notify  func(service.ChannelEvent)
}

func (c *channelRunSteps) event(ev AgenticEvent) {
	switch ev.Type {
	case "tool_call":
		if ev.ToolName == "" || len(c.list) >= service.ChannelMaxSteps {
			return
		}
		if c.open == nil {
			c.open, c.started = map[string]int{}, map[string]time.Time{}
		}
		c.open[ev.ToolID], c.started[ev.ToolID] = len(c.list), time.Now()
		c.list = append(c.list, service.ChannelRunStep{Tool: clipChannelText(ev.ToolName, 64), Status: service.ChannelStepRunning})
		c.send(len(c.list)-1, c.list[len(c.list)-1].Tool)
	case "tool_result":
		i, ok := c.open[ev.ToolID]
		if !ok {
			return
		}
		delete(c.open, ev.ToolID)
		c.list[i].MS = time.Since(c.started[ev.ToolID]).Milliseconds()
		c.list[i].Status = service.ChannelStepOK
		if strings.HasPrefix(ev.Result, "Error:") {
			c.list[i].Status = service.ChannelStepError
		}
		c.send(i, "")
	}
}

func (c *channelRunSteps) send(i int, detail string) {
	step := c.list[i]
	c.notify(service.ChannelEvent{Detail: detail, Step: &step, StepIndex: i})
}

// finished is the list to store; a call cut off by a stop did not succeed.
func (c *channelRunSteps) finished() []service.ChannelRunStep {
	for i := range c.list {
		if c.list[i].Status == service.ChannelStepRunning {
			c.list[i].Status = service.ChannelStepError
		}
	}
	return c.list
}
