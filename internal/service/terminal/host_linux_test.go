package terminal

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
)

func terminalReadUntil(t *testing.T, a *Attachment, marker string) string {
	t.Helper()
	type result struct {
		text string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		var text strings.Builder
		buffer := make([]byte, 8192)
		for text.Len() < 1024*1024 {
			n, err := a.File.Read(buffer)
			text.Write(buffer[:n])
			if strings.Contains(text.String(), marker) || err != nil {
				ch <- result{text.String(), err}
				return
			}
		}
		ch <- result{text.String(), fmt.Errorf("too much output")}
	}()
	select {
	case result := <-ch:
		if !strings.Contains(result.text, marker) {
			t.Fatalf("missing %q: %v: %q", marker, result.err, result.text)
		}
		return result.text
	case <-time.After(5 * time.Second):
		a.Close()
		t.Fatalf("timed out reading %q", marker)
		return ""
	}
}

// Real tmux and PTY coverage without requiring root or modifying a personal
// tmux server. The explicit socket lives only in the test's temporary directory.
func TestTerminalPTYReattach(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "tmux.sock")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", tmuxStartArgs(socket, "/bin/sh")...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "TERM=xterm-256color", "LANG=C.UTF-8"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", socket, "kill-server").Run() })
	attach := func() *Attachment {
		a, err := attachSocket(ctx, socket, account.Username, 100, 35)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		return a
	}
	a := attach()
	_, _ = a.File.Write([]byte("export AT_TEST_PERSIST=survived; printf 'first-%s\\n' ready\n"))
	terminalReadUntil(t, a, "first-ready")
	paneTTY, err := exec.CommandContext(ctx, "tmux", "-S", socket, "display-message", "-p", "-t", "shell", "#{pane_tty}").Output()
	if err != nil {
		t.Fatal(err)
	}
	paneSize := func() string {
		out, err := exec.CommandContext(ctx, "stty", "-F", strings.TrimSpace(string(paneTTY)), "size").Output()
		if err != nil {
			t.Fatalf("read pane size: %v %q", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// A client resizes only its own viewport. The shared window the shell's
	// programs see must not follow it, or a phone watching a desktop shell would
	// reflow the writer's screen; the small client is letterboxed instead. This
	// needs `window-size manual`, which tmux before 3.1 does not have.
	if err := a.Resize(90, 40); err != nil {
		t.Fatal(err)
	}
	option, _ := exec.CommandContext(ctx, "tmux", "-S", socket, "show-options", "-gv", "window-size").Output()
	if strings.TrimSpace(string(option)) == "manual" {
		// A reflow would arrive with the client's SIGWINCH, so give it time to
		// happen rather than asserting on an instant the change could miss.
		time.Sleep(250 * time.Millisecond)
		if got := paneSize(); got != "30 120" {
			t.Fatalf("viewport resize reflowed the shared window: %q", got)
		}
	}
	// The control holder resizes the window itself. SIGWINCH is asynchronous;
	// wait for tmux to propagate it to the inner pane before asking the shell's
	// tty for its dimensions.
	resizeWindowSocket(ctx, socket, 90, 40)
	deadline := time.Now().Add(2 * time.Second)
	for paneSize() != "40 90" {
		if time.Now().After(deadline) {
			t.Fatalf("pane did not resize: %q", paneSize())
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = a.File.Write([]byte("stty size; printf 'size-%s\\n' ready\n"))
	if text := terminalReadUntil(t, a, "size-ready"); !strings.Contains(text, "40 90") {
		t.Fatalf("resize not applied: %q", text)
	}
	a.Close()
	if out, err := exec.CommandContext(ctx, "tmux", "-S", socket, "has-session", "-t", "shell").CombinedOutput(); err != nil {
		t.Fatalf("disconnect killed session: %s %v", out, err)
	}
	b := attach()
	_, _ = b.File.Write([]byte("printf 'persist-%s\\n' \"$AT_TEST_PERSIST\"\n"))
	terminalReadUntil(t, b, "persist-survived")
	for _, args := range [][]string{{"show-options", "-gv", "status"}, {"show-options", "-gv", "prefix"}} {
		out, err := exec.CommandContext(ctx, "tmux", append([]string{"-S", socket}, args...)...).Output()
		if err != nil || (strings.TrimSpace(string(out)) != "off" && strings.TrimSpace(string(out)) != "None") {
			t.Fatalf("tmux UI not hidden: %q %v", out, err)
		}
	}
}

// The scroll keys must move tmux's history, never the shell's command history,
// and typing must land in the shell again without leaving a mode by hand.
func TestTerminalScrollKeys(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "tmux.sock")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", tmuxStartArgs(socket, "/bin/sh")...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "TERM=xterm-256color", "LANG=C.UTF-8"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start tmux: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", socket, "kill-server").Run() })
	a, err := attachSocket(ctx, socket, account.Username, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	waitFor := func(format, want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			out, err := exec.CommandContext(ctx, "tmux", "-S", socket, "display-message", "-p", "-t", "shell", format).CombinedOutput()
			got := strings.TrimSpace(string(out))
			if err == nil && got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s = %q (%v), want %q", format, got, err, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	const up, down = "\x1b[57500~", "\x1b[57501~"
	_, _ = a.File.Write([]byte("seq 1 200; printf 'filled-%s\\n' ready\n"))
	terminalReadUntil(t, a, "filled-ready")
	_, _ = a.File.Write([]byte(strings.Repeat(up, 5)))
	waitFor("#{pane_in_mode} #{scroll_position}", "1 5")
	_, _ = a.File.Write([]byte(strings.Repeat(down, 5)))
	waitFor("#{pane_in_mode}", "0")
	_, _ = a.File.Write([]byte(strings.Repeat(up, 5)))
	waitFor("#{pane_in_mode} #{scroll_position}", "1 5")
	_, _ = a.File.Write([]byte("printf 'typed-%s\\n' ready\n"))
	terminalReadUntil(t, a, "typed-ready")
	waitFor("#{pane_in_mode}", "0")
	// A full-screen program without mouse support gets arrow keys instead.
	_, _ = a.File.Write([]byte("printf '\\033[?1049h'; cat -v\n"))
	waitFor("#{alternate_on}", "1")
	_, _ = a.File.Write([]byte(up + down))
	terminalReadUntil(t, a, "^[[A^[[B")
	waitFor("#{pane_in_mode}", "0")
}

func TestTerminalInvalidIDs(t *testing.T) {
	for _, id := range []string{"", "../../etc/passwd", "-x", "a;touch /tmp/oops", strings.Repeat("Z", 26)} {
		if err := Start(t.Context(), id, "root"); err == nil {
			t.Errorf("Start accepted %q", id)
		}
		if err := Stop(t.Context(), id); err == nil {
			t.Errorf("Stop accepted %q", id)
		}
	}
}

// Opt-in because this creates/stops a real transient system service. It never
// touches the deployed AT service. Run as root on a systemd test host.
func TestTerminalSystemdLifecycle(t *testing.T) {
	if os.Getenv("AT_TEST_HOST_TERMINAL") != "1" {
		t.Skip("set AT_TEST_HOST_TERMINAL=1 on a root/systemd test host")
	}
	if h := LocalHost(); !h.Available {
		t.Fatal(h.Reason)
	}
	id := ulid.Make().String()
	username := os.Getenv("AT_TEST_TERMINAL_USER")
	if username == "" {
		username = "root"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := Start(ctx, id, username); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := Stop(ctx, id); err != nil {
			t.Error(err)
		}
	})
	a, err := Attach(ctx, id, username, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	_, _ = a.File.Write([]byte("export AT_TEST_STATE=preserved; printf 'unit-%s\\n' ready\n"))
	terminalReadUntil(t, a, "unit-ready")
	a.Close()
	// Idempotent start is what another AT instance/restart sees.
	if err := Start(ctx, id, username); err != nil {
		t.Fatal(err)
	}
	b, err := Attach(ctx, id, username, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	_, _ = b.File.Write([]byte("printf 'state-%s\\n' \"$AT_TEST_STATE\"\n"))
	terminalReadUntil(t, b, "state-preserved")
	if err := Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if Alive(ctx, id) {
		t.Fatal("stopped terminal still alive")
	}
}
