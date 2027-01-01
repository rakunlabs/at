package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Deliverables of task work: a branch in its own Git worktree for software,
// files in the task's work directory for everything else.

const taskCheckTimeout = 30 * time.Minute

// ─── Software ───

func (r *taskWorkRun) space(ctx context.Context) (*developerRuntimeHandle, context.Context, error) {
	h, ctx, err := r.s.openDeveloperRuntime(contextWithDeveloperSpace(ctx, r.work.Spec.Space), false)
	if err != nil {
		if errors.Is(err, errDeveloperSpaceStopped) {
			return nil, ctx, taskProblem("The Developer Space is stopped. Start it, then continue.")
		}
		return nil, ctx, err
	}
	if err := r.s.developerMCPUsable(h); err != nil {
		return nil, ctx, taskProblem("The Developer Space is not available: " + err.Error())
	}
	return h, ctx, nil
}

func (r *taskWorkRun) git(ctx context.Context, h *developerRuntimeHandle, project string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := r.s.developerGit(ctx, h, project, args...)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return strings.TrimSpace(out), taskProblem(err.Error())
	}
	return strings.TrimSpace(out), nil
}

func (r *taskWorkRun) prepareWorktree(ctx context.Context) error {
	w := r.work
	h, ctx, err := r.space(ctx)
	if err != nil {
		return err
	}
	project := w.Spec.Project
	if w.Deliverable == nil {
		base := w.Spec.BaseBranch
		if base == "" {
			if base, err = r.git(ctx, h, project, "symbolic-ref", "--short", "HEAD"); err != nil {
				return err
			}
		}
		if !service.ValidDeveloperBranch(base) {
			return taskProblem("The project is not on a branch; name the base branch.")
		}
		if _, err := r.git(ctx, h, project, "rev-parse", "--verify", "refs/heads/"+base); err != nil {
			return taskProblem("The project has no local branch " + base + ".")
		}
		short := strings.ToLower(w.TaskID[max(0, len(w.TaskID)-8):])
		// The default space may change while the work is going on.
		w.Spec.Space = h.space.ID
		w.Deliverable = &service.TaskDeliverable{Base: base, Branch: "task/" + short, Worktree: project + "-task-" + short}
	}
	d := w.Deliverable
	if w.Stage == service.TaskStageDeliver {
		return nil // merge looks at what is left itself
	}
	if branch, err := r.git(ctx, h, d.Worktree, "symbolic-ref", "--short", "HEAD"); err == nil && branch == d.Branch {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_, _ = r.git(ctx, h, project, "worktree", "prune")
	args := []string{"worktree", "add", "-b", d.Branch, service.DeveloperAbsolutePath(d.Worktree), d.Base}
	if _, err := r.git(ctx, h, project, "rev-parse", "--verify", "refs/heads/"+d.Branch); err == nil {
		args = []string{"worktree", "add", service.DeveloperAbsolutePath(d.Worktree), d.Branch}
	}
	_, err = r.git(ctx, h, project, args...)
	return err
}

func (r *taskWorkRun) collect(ctx context.Context, final string) error {
	w := r.work
	if w.Spec.Kind != service.TaskKindSoftware {
		return r.collectFiles(ctx, final)
	}
	h, ctx, err := r.space(ctx)
	if err != nil {
		return err
	}
	d := w.Deliverable
	status, err := r.git(ctx, h, d.Worktree, "status", "--porcelain")
	if err != nil {
		return err
	}
	if status != "" {
		if _, err := r.s.developerCommit(ctx, h, d.Worktree, map[string]any{"message": r.task.Title, "all": true}); err != nil {
			return taskFlaw("The changes could not be committed: " + err.Error())
		}
	}
	// The branch is what gets judged, wherever the agent left HEAD.
	if _, err := r.git(ctx, h, d.Worktree, "checkout", "-B", d.Branch); err != nil {
		return err
	}
	if count, err := r.git(ctx, h, d.Worktree, "rev-list", "--count", d.Base+"..HEAD"); err != nil {
		return err
	} else if count == "0" {
		return taskFlaw("Nothing was changed in the project.")
	}
	if d.Commit, err = r.git(ctx, h, d.Worktree, "rev-parse", "HEAD"); err != nil {
		return err
	}
	if d.Stat, err = r.git(ctx, h, d.Worktree, "diff", "--no-ext-diff", "--stat", d.Base+"...HEAD"); err != nil {
		return err
	}
	diff, err := r.git(ctx, h, d.Worktree, "diff", "--no-ext-diff", d.Base+"...HEAD")
	if err != nil {
		return err
	}
	d.Diff, d.Stat = clipChannelText(diff, taskWorkTextBytes), clipChannelText(d.Stat, 20000)
	d.Text, d.Version = clipChannelText(final, 20000), d.Commit
	return nil
}

// restoreWorktree puts the worktree back to the recorded commit, so neither a
// check nor the verifier can change what is approved.
func (r *taskWorkRun) restoreWorktree(ctx context.Context) error {
	h, ctx, err := r.space(ctx)
	if err != nil {
		return err
	}
	d := r.work.Deliverable
	if _, err := r.git(ctx, h, d.Worktree, "checkout", "-f", "-B", d.Branch, d.Commit); err != nil {
		return err
	}
	_, err = r.git(ctx, h, d.Worktree, "clean", "-fd")
	return err
}

func (r *taskWorkRun) runCheckCommands(ctx context.Context) ([]service.TaskEvidence, error) {
	h, ctx, err := r.space(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.restoreWorktree(ctx); err != nil {
		return nil, err
	}
	// A terminal of its own, so nothing an agent exported reaches the checks.
	ctx = contextWithSessionID(ctx, "task-checks:"+r.work.TaskID)
	var evidence []service.TaskEvidence
	for _, command := range r.work.Spec.Checks {
		r.setActivity(command)
		out, err := r.s.runDeveloperBash(ctx, h, r.work.Deliverable.Worktree, map[string]any{
			"command": command, "timeout": float64(taskCheckTimeout.Milliseconds()), "reset": true,
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(out) > taskWorkDetailBytes {
			out = "…" + strings.ToValidUTF8(out[len(out)-taskWorkDetailBytes:], "")
		}
		if err != nil {
			out = strings.TrimSpace(out + "\n" + err.Error())
		}
		evidence = append(evidence, service.TaskEvidence{Name: command, OK: err == nil, Detail: out})
	}
	return evidence, r.restoreWorktree(ctx)
}

// merge lands the approved branch. Work on one project lands one at a time:
// the base is merged in first and the checks run again on the combination.
func (r *taskWorkRun) merge(ctx context.Context) (string, []service.TaskEvidence, error) {
	d, project := r.work.Deliverable, r.work.Spec.Project
	h, ctx, err := r.space(ctx)
	if err != nil {
		return "", nil, err
	}
	r.setActivity("waiting for other merges")
	release, err := r.s.taskMergeLocks.acquire(ctx, h.space.ID+"/"+project)
	if err != nil {
		return "", nil, err
	}
	defer release()
	r.setActivity("merging")
	done := func() string {
		_, _ = r.git(ctx, h, project, "worktree", "remove", "--force", service.DeveloperAbsolutePath(d.Worktree))
		_, _ = r.git(ctx, h, project, "branch", "-D", d.Branch)
		return fmt.Sprintf("Merged into `%s` as `%s`. It is not pushed.", d.Base, d.Commit[:min(12, len(d.Commit))])
	}
	// A restart may have come after the merge.
	if _, err := r.git(ctx, h, project, "merge-base", "--is-ancestor", d.Commit, d.Base); err == nil {
		return done(), nil, nil
	}
	head, err := r.git(ctx, h, project, "rev-parse", "refs/heads/"+d.Branch)
	if err != nil {
		return "", nil, err
	}
	if head != d.Commit {
		return "", nil, taskProblem("The branch " + d.Branch + " changed after the result was approved. Send it back to have it checked again.")
	}
	var evidence []service.TaskEvidence
	if _, err := r.git(ctx, h, project, "merge-base", "--is-ancestor", d.Base, d.Branch); err != nil {
		if err := r.restoreWorktree(ctx); err != nil {
			return "", nil, err
		}
		dir := service.DeveloperAbsolutePath(d.Worktree)
		_, stderr, code, err := h.manager.ExecArgs(ctx, h.scope, h.cfg, dir, r.s.developerCommitIdentity(ctx, h, dir), "git", "merge", "--no-edit", d.Base)
		if err != nil {
			return "", nil, err
		}
		if code != 0 {
			files, _ := r.git(ctx, h, d.Worktree, "diff", "--name-only", "--diff-filter=U")
			_, _ = r.git(ctx, h, d.Worktree, "merge", "--abort")
			if files == "" {
				files = stderr
			}
			return "", nil, taskFlaw("It conflicts with newer changes on " + d.Base + ":\n" + files + "\nThe branch " + d.Base + " has to be merged into this one and the conflict resolved, keeping what both sides meant.")
		}
		if d.Commit, err = r.git(ctx, h, d.Worktree, "rev-parse", "HEAD"); err != nil {
			return "", nil, err
		}
		if err := r.store.SaveTaskWork(ctx, r.work); err != nil {
			return "", nil, err
		}
		if evidence, err = r.runCheckCommands(ctx); err != nil {
			return "", nil, err
		}
		if failed := failedEvidence(evidence); failed != "" {
			return "", evidence, taskFlaw("Together with the newer changes on " + d.Base + " these checks fail:\n" + failed)
		}
	}
	if current, err := r.git(ctx, h, project, "symbolic-ref", "--short", "HEAD"); err == nil && current == d.Base {
		_, err = r.git(ctx, h, project, "merge", "--ff-only", d.Branch)
		if err != nil {
			return "", evidence, taskProblem("The project folder could not take the merge, usually because of uncommitted changes there:\n" + err.Error())
		}
	} else if _, err := r.git(ctx, h, project, "fetch", ".", "refs/heads/"+d.Branch+":refs/heads/"+d.Base); err != nil {
		return "", evidence, err
	}
	return done(), evidence, nil
}

// ─── Files ───

func taskWorkDir(taskID string) string { return path.Join("tasks", taskID, "work") }

// withWorkDir points the run's tools at the task's own directory.
func (r *taskWorkRun) withWorkDir(ctx context.Context) (context.Context, error) {
	dir, err := executionDir(ctx, taskWorkDir(r.work.TaskID))
	if err != nil {
		return ctx, err
	}
	return contextWithChatInlineImageSink(workflow.ContextWithWorkDir(ctx, dir), newChatInlineImageSink(dir)), nil
}

func executionDir(ctx context.Context, rel string) (string, error) {
	_, base, ok := service.ExecutionFromContext(ctx)
	if !ok || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", service.ErrExecutionDenied
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", fmt.Errorf("open workspace: %w", err)
	}
	defer root.Close() //nolint:errcheck
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return "", fmt.Errorf("create work directory: %w", err)
	}
	return filepath.Join(base, filepath.FromSlash(rel)), nil
}

func (r *taskWorkRun) readFiles(ctx context.Context) ([]service.TaskWorkFile, error) {
	ctx, err := r.withWorkDir(ctx)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(workflow.WorkDirFromContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("open work directory: %w", err)
	}
	defer root.Close() //nolint:errcheck
	var files []service.TaskWorkFile
	names := map[string]bool{}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && strings.HasPrefix(path.Base(name), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if names[path.Base(name)] {
			return taskFlaw("Two files are named " + path.Base(name) + "; give every file its own name.")
		}
		names[path.Base(name)] = true
		if len(files) == maxTaskArtifacts {
			return taskFlaw(fmt.Sprintf("There are more than %d files; keep only the finished ones.", maxTaskArtifacts))
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck
		contentType, size, checksum, err := inspectStorageFile(f)
		if err != nil {
			return err
		}
		files = append(files, service.TaskWorkFile{Name: name, ContentType: contentType, SizeBytes: size, Checksum: checksum})
		return nil
	})
	return files, err
}

func filesVersion(text string, files []service.TaskWorkFile) string {
	parts := []string{text}
	for _, f := range files {
		parts = append(parts, f.Name, f.Checksum)
	}
	return shortHash(parts...)
}

func (r *taskWorkRun) collectFiles(ctx context.Context, final string) error {
	files, err := r.readFiles(ctx)
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(final, workflow.WorkDirFromContext(ctx)+"/", "")
	if len(text) > taskWorkTextBytes {
		return taskFlaw("The answer is too long; save the result as a file.")
	}
	if r.work.Spec.Kind == service.TaskKindMedia && len(files) == 0 {
		return taskFlaw("No finished files were left in the work directory.")
	}
	r.work.Deliverable = &service.TaskDeliverable{Text: text, Files: files, Version: filesVersion(text, files)}
	return nil
}

// checkFiles catches empty files and files that are not what their name says.
func (r *taskWorkRun) checkFiles() []service.TaskEvidence {
	var evidence []service.TaskEvidence
	for _, f := range r.work.Deliverable.Files {
		e := service.TaskEvidence{Name: f.Name, OK: true, Detail: f.ContentType + ", " + humanBytes(f.SizeBytes)}
		want, _, _ := strings.Cut(mime.TypeByExtension(strings.ToLower(path.Ext(f.Name))), "/")
		got, _, _ := strings.Cut(f.ContentType, "/")
		switch {
		case f.SizeBytes == 0:
			e.OK, e.Detail = false, "The file is empty."
		case (want == "image" || want == "video" || want == "audio") && got == "text" && path.Ext(f.Name) != ".svg":
			e.OK, e.Detail = false, "The name says "+want+", but the content is "+f.ContentType+"."
		}
		evidence = append(evidence, e)
	}
	return evidence
}

// verifierFiles gives the verifier its own copy of the files, with the ones a
// model can read attached.
func (r *taskWorkRun) verifierFiles(ctx context.Context) (context.Context, []service.ContentBlock, func(), error) {
	rel := path.Join("tasks", r.work.TaskID, "verify")
	_, base, _ := service.ExecutionFromContext(ctx)
	clean := func() {
		if root, err := os.OpenRoot(base); err == nil {
			_ = root.RemoveAll(rel)
			_ = root.Close()
		}
	}
	clean()
	dir, err := executionDir(ctx, rel)
	if err != nil {
		return ctx, nil, clean, err
	}
	var blocks []service.ContentBlock
	budget := channelFilesModelBytes
	for _, f := range r.work.Deliverable.Files {
		data, err := copyTaskFile(filepath.Join(base, filepath.FromSlash(taskWorkDir(r.work.TaskID))), dir, f)
		if err != nil {
			return ctx, nil, clean, fmt.Errorf("copy %s for the verifier: %w", f.Name, err)
		}
		if data == nil || len(data) > budget {
			continue
		}
		kind := ""
		switch f.ContentType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			kind = "image"
		case "application/pdf":
			kind = "document"
		default:
			if len(data) > channelFileTextBytes || !utf8.Valid(data) {
				continue
			}
		}
		budget -= len(data)
		label := service.ContentBlock{Type: "text", Text: "File " + f.Name + ":"}
		if kind == "" {
			label.Text += "\n```\n" + string(data) + "\n```"
			blocks = append(blocks, label)
			continue
		}
		blocks = append(blocks, label, service.ContentBlock{Type: kind, Source: &service.MediaSource{
			Type: "base64", MediaType: f.ContentType, Data: base64.StdEncoding.EncodeToString(data), Filename: path.Base(f.Name),
		}})
	}
	return workflow.ContextWithWorkDir(ctx, dir), blocks, clean, nil
}

// copyTaskFile copies one file and returns its bytes when a model could read
// them.
func copyTaskFile(from, to string, f service.TaskWorkFile) ([]byte, error) {
	src, err := os.OpenRoot(from)
	if err != nil {
		return nil, err
	}
	defer src.Close() //nolint:errcheck
	dst, err := os.OpenRoot(to)
	if err != nil {
		return nil, err
	}
	defer dst.Close() //nolint:errcheck
	in, err := src.Open(f.Name)
	if err != nil {
		return nil, err
	}
	defer in.Close() //nolint:errcheck
	if err := dst.MkdirAll(path.Dir(f.Name), 0o700); err != nil {
		return nil, err
	}
	out, err := dst.Create(f.Name)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return nil, err
	}
	if err := out.Close(); err != nil || f.SizeBytes > channelFileModelBytes {
		return nil, err
	}
	return dst.ReadFile(f.Name)
}

func (r *taskWorkRun) deliverFiles(ctx context.Context) (string, error) {
	d := r.work.Deliverable
	files, err := r.readFiles(ctx)
	if err != nil {
		return "", err
	}
	if len(d.Files) == 0 {
		return "", nil
	}
	if filesVersion(d.Text, files) != d.Version {
		return "", taskProblem("The files changed after the result was approved. Send it back to have them checked again.")
	}
	ctx, err = r.withWorkDir(ctx)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name)
	}
	folder, err := r.s.deliverTaskArtifacts(ctx, r.task, names)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", taskProblem("The files could not be stored: " + err.Error())
	}
	d.Folder = folder
	return "Files: " + taskArtifactFolderLink(folder), nil
}
