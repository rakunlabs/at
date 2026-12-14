package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

const (
	developerReadDefaultLines = 2000
	developerReadMaxLineRunes = 2000

	// The default applies when the model names no timeout. There is no upper
	// bound: builds, test suites and deploys may need far longer, and the
	// model states how long it expects. A timeout only ends the command; the
	// conversation gets the error and goes on.
	developerBashDefaultTimeout = 2 * time.Minute
	developerBashOutputMaxBytes = 30000

	// developerListingMaxBytes bounds what dev_search and dev_glob return, so
	// one broad pattern cannot fill the model's context; the result says how
	// much more there is and how to narrow it.
	developerListingMaxBytes      = 30000
	developerSearchDefaultMatches = 200
)

const developerBashDescription = "Run a shell command in the project folder with `bash -c` (falls back to `sh` when bash is missing). " +
	"Pipes, redirection, `&&`, environment variables and globbing work. Without session each call is a fresh shell in the project folder. " +
	"Pass session (a short name like \"api\" or \"ui\") to work like a terminal tab: the working directory and exported variables carry over between calls with the same session, so `cd` once and keep going; use separate sessions for separate folders or tasks. " +
	"PATH already includes ~/.local/bin, ~/go/bin, /usr/local/go/bin and ~/.cargo/bin, where tools installed into the persistent home survive a restart. " +
	"The default timeout is 2 minutes; pass timeout in milliseconds for anything longer (no upper limit, so set what the command really needs). A command that runs longer is killed and you get the error, the conversation goes on. stdout and stderr are combined, and long output is truncated in the middle. " +
	"Do not use it for reading, searching or editing files: use dev_read_file, dev_glob, dev_search and dev_edit_file instead. " +
	"For servers, watchers or anything that runs long, pass background: true: the command keeps running after the call, and dev_bash_output / dev_bash_kill read and stop it."

// developerShellPath puts the usual per-user tool directories in front of the
// exec's PATH. `docker exec` starts with the image's minimal PATH and no login
// shell, so Go, `go install`-ed tools, pip --user / npm prefix installs and
// cargo binaries are otherwise missing from every command and formatter.
// Directories that do not exist are harmless in PATH.
const developerShellPath = `h="${HOME:-/root}"; export PATH="$h/.local/bin:$h/go/bin:/usr/local/go/bin:$h/.cargo/bin:${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"; unset h` + "\n"

// developerShellSessionDir holds the state of named dev_bash sessions in
// the container: <name>.cwd (working directory) and <name>.env (exported
// variables, as `export -p` prints them). /tmp lives as long as the
// container, like a terminal.
const developerShellSessionDir = "/tmp/at-shells"

var developerSessionNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,39}$`)

// developerSessionPrelude enters a session's directory and variables for a
// background job (the name is validated, so it needs no quoting).
func developerSessionPrelude(session string) string {
	d := developerShellSessionDir + "/" + session
	return "if [ -f " + d + ".env ]; then . " + d + ".env 2>/dev/null; fi; if [ -f " + d + ".cwd ]; then cd \"$(cat " + d + ".cwd)\" 2>/dev/null || true; fi; "
}

// developerSessionScript wraps a command so it starts in the session's
// directory with its variables, and saves both afterwards (also when the
// command fails). Variables the shell manages itself are not restored: they
// are unset before `export -p`, never filtered out of its output line by
// line — a multi-line value would leave its continuation lines behind, and
// the next call's `.` of that broken file made dash exit silently (empty
// output, status 2) for every later command in the session.
const developerSessionScript = `d="$AT_SESSION_DIR"; mkdir -p "$d" 2>/dev/null
at_f="$d/$AT_SESSION"
if [ -f "$at_f.env" ]; then . "$at_f.env" 2>/dev/null; fi
if [ -f "$at_f.cwd" ]; then cd "$(cat "$at_f.cwd")" 2>/dev/null || true; fi
eval "$AT_USER_COMMAND"
at_rc=$?
pwd > "$at_f.cwd" 2>/dev/null
for at_v in $(env | sed -n 's/^\(AT_[A-Za-z0-9_]*\)=.*/\1/p;s/^\(BASH_[A-Za-z0-9_%]*\)=.*/\1/p'); do unset "$at_v" 2>/dev/null; done
unset PWD OLDPWD SHLVL _ HOSTNAME TERM SHELL 2>/dev/null
export -p > "$at_f.env" 2>/dev/null
exit $at_rc`

// developerNumberedLines renders content like `cat -n`: a right-aligned line
// number, a tab, then the line. offset is 1-based.
func developerNumberedLines(content string, offset, limit int) string {
	if content == "" {
		return "(empty file)"
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 || limit > developerReadDefaultLines*5 {
		limit = developerReadDefaultLines
	}
	if offset > len(lines) {
		return fmt.Sprintf("(offset %d is past the end of the file, which has %d lines)", offset, len(lines))
	}
	end := min(len(lines), offset-1+limit)
	var b strings.Builder
	for i := offset - 1; i < end; i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		if runes := []rune(line); len(runes) > developerReadMaxLineRunes {
			line = string(runes[:developerReadMaxLineRunes]) + "… [line truncated]"
		}
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, line)
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "(showing lines %d-%d of %d; pass offset %d to continue)\n", offset, end, len(lines), end+1)
	}
	return b.String()
}

// developerGlobRegexp compiles a doublestar glob. `**` crosses directories,
// `*` and `?` stay within one segment, `{a,b}` is alternation and `[...]` a
// character class. A pattern without a slash matches the base name at any
// depth, as in ripgrep/OpenCode.
func developerGlobRegexp(pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	if pattern == "" {
		return nil, fmt.Errorf("pattern is required")
	}
	if !strings.Contains(pattern, "/") {
		pattern = "**/" + pattern
	}
	var b strings.Builder
	b.WriteString("^")
	depth := 0
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '*' && i+1 < len(pattern) && pattern[i+1] == '*':
			i++
			if i+1 < len(pattern) && pattern[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			depth++
			b.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case c == ',' && depth > 0:
			b.WriteString("|")
		case c == '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				return nil, fmt.Errorf("invalid glob: unclosed [")
			}
			class := pattern[i+1 : i+1+end]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("invalid glob: unclosed {")
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func (s *Server) readDeveloperFileNumbered(ctx context.Context, h *developerRuntimeHandle, project, rel string, offset, limit int) (string, error) {
	raw, err := s.runDeveloperFS(ctx, h, nil, "read", project, rel)
	var refusal *developerFSError
	if errors.As(err, &refusal) && refusal.message == "not a file" {
		return s.listDeveloperFolder(ctx, h, project, rel)
	}
	if err != nil {
		return "", err
	}
	var file struct {
		Content  string `json:"content"`
		Binary   bool   `json:"binary"`
		TooLarge bool   `json:"too_large"`
		Size     int64  `json:"size"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return "", err
	}
	if file.Binary {
		return "", fmt.Errorf("%s is a binary file (%d bytes)", rel, file.Size)
	}
	if file.TooLarge {
		return "", fmt.Errorf("%s is %d bytes, above the 2 MiB read limit; use search or bash (sed -n, head, tail) to inspect it", rel, file.Size)
	}
	return developerNumberedLines(file.Content, offset, limit), nil
}

// listDeveloperFolder answers dev_read_file on a folder: models often read a
// directory to see what is in it, and "not a file" only costs them a turn.
func (s *Server) listDeveloperFolder(ctx context.Context, h *developerRuntimeHandle, project, rel string) (string, error) {
	raw, err := s.runDeveloperFS(ctx, h, nil, "list", project, rel)
	if err != nil {
		return "", err
	}
	var listing struct {
		Entries   []developerFolderEntry `json:"entries"`
		Truncated bool                   `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &listing); err != nil {
		return "", err
	}
	return developerFolderListing(rel, listing.Entries, listing.Truncated), nil
}

// developerFolderEntry is one entry of an at-devfs "list" result.
type developerFolderEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

func developerFolderListing(rel string, entries []developerFolderEntry, truncated bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s is a folder; its entries (use dev_glob to find files deeper down):\n", rel)
	if len(entries) == 0 {
		b.WriteString("(empty)\n")
	}
	for i, entry := range entries {
		if b.Len() > developerListingMaxBytes {
			fmt.Fprintf(&b, "[%d more entries]\n", len(entries)-i)
			break
		}
		switch entry.Type {
		case "dir":
			b.WriteString(entry.Name + "/\n")
		case "file":
			fmt.Fprintf(&b, "%s (%d bytes)\n", entry.Name, entry.Size)
		default:
			fmt.Fprintf(&b, "%s (%s)\n", entry.Name, entry.Type)
		}
	}
	if truncated {
		b.WriteString("[listing stopped at 5000 entries]\n")
	}
	return b.String()
}

// runDeveloperBash runs one shell command. The timeout is the tool's own
// argument because builds and test suites routinely need minutes.
func (s *Server) runDeveloperBash(ctx context.Context, h *developerRuntimeHandle, project string, args map[string]any) (string, error) {
	command := stringArg(args, "command")
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("command is required")
	}
	timeout := developerBashTimeout(args)
	// Leave the process a moment to be killed by `timeout` itself, so the
	// report says "timed out" instead of the exec failing on our deadline.
	ctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	seconds := max(1, int(timeout/time.Second))
	// `exec 2>&1` interleaves stderr with stdout in the order it was written.
	// timeout(1) is coreutils/busybox; without it the outer deadline applies.
	script := developerShellPath + `if command -v bash >/dev/null 2>&1; then sh=bash; else sh=sh; fi
exec 2>&1
if command -v timeout >/dev/null 2>&1; then exec timeout -s KILL "$AT_TIMEOUT" "$sh" -c "$AT_COMMAND"; fi
exec "$sh" -c "$AT_COMMAND"`
	env := map[string]string{"AT_COMMAND": command, "AT_TIMEOUT": fmt.Sprint(seconds)}
	session := strings.TrimSpace(stringArg(args, "session"))
	if session != "" {
		if !developerSessionNamePattern.MatchString(session) {
			return "", fmt.Errorf("session must be 1-40 letters, digits, '.', '_' or '-'")
		}
		env["AT_COMMAND"] = developerSessionScript
		env["AT_USER_COMMAND"] = command
		env["AT_SESSION"] = session
		env["AT_SESSION_DIR"] = developerShellSessionDir
	}
	stdout, stderr, code, err := s.containerManager.ExecArgs(ctx, h.scope, h.cfg, service.DeveloperAbsolutePath(project), env, "sh", "-c", script)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("command timed out after %s", timeout)
		}
		return "", err
	}
	output := developerClipOutput(stdout + stderr)
	switch {
	case code == 137 && seconds > 0:
		return output, fmt.Errorf("command was killed after the %s timeout (pass a larger timeout if it needs longer)", timeout)
	case code != 0:
		return output, fmt.Errorf("command exited with code %d", code)
	}
	if strings.TrimSpace(output) == "" {
		return "(no output)", nil
	}
	return output, nil
}

// developerBashTimeout reads the command's own timeout. There is no upper
// bound; the value is clamped only so a huge number cannot overflow.
func developerBashTimeout(args map[string]any) time.Duration {
	const maxMs = int64(math.MaxInt64/time.Millisecond) / 2
	if f, ok := args["timeout"].(float64); ok && f >= float64(maxMs) {
		return time.Duration(maxMs) * time.Millisecond
	}
	ms := intArg(args["timeout"], 0)
	if ms <= 0 {
		return developerBashDefaultTimeout
	}
	return time.Duration(min(int64(ms), maxMs)) * time.Millisecond
}

// developerClipOutput keeps the start and end of long output, where a build or
// test runner prints its command line and its verdict.
func developerClipOutput(output string) string {
	if len(output) <= developerBashOutputMaxBytes {
		return output
	}
	head, tail := developerBashOutputMaxBytes/2, developerBashOutputMaxBytes/2
	omitted := len(output) - head - tail
	return strings.ToValidUTF8(output[:head], "") + fmt.Sprintf("\n\n… [%d bytes omitted] …\n\n", omitted) + strings.ToValidUTF8(output[len(output)-tail:], "")
}

// developerProjectFilePath validates a tool path relative to the project.
func developerProjectFilePath(raw string) (string, error) {
	clean, err := service.CleanDeveloperPath(raw)
	if err != nil {
		return "", err
	}
	if clean == "" {
		return "", errors.New("path is required")
	}
	return clean, nil
}

func developerSliceArg(args map[string]any, key string) []any {
	value, _ := args[key].([]any)
	return value
}

func developerJoin(project, rel string) string {
	if project == "" {
		return rel
	}
	return project + "/" + rel
}
