//go:build windows

package devmachine

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// prepareCommand: Windows has no process groups in os/exec; killing the
// process is the best effort.
func prepareCommand(cmd *exec.Cmd) {
	cmd.Cancel = func() error { killCommand(cmd); return nil }
}

func killCommand(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// startShell opens PowerShell (or cmd) in a ConPTY pseudo console, so
// full-screen programs (vim, htop-like tools, TUI installers) work like in
// Windows Terminal. Windows older than 10 1809 has no ConPTY: the shell then
// runs on plain pipes, where line-based commands still work.
func startShell(ctx context.Context, dir string, env []string, cols, rows uint16) (terminal, error) {
	argv := windowsShell()
	if cols < 2 || rows < 2 {
		cols, rows = 120, 30
	}
	t, err := startConPTY(argv, dir, env, cols, rows)
	if err == nil {
		return t, nil
	}
	return startPipeShell(ctx, argv, dir, env)
}

func windowsShell() []string {
	for _, name := range []string{"pwsh.exe", "powershell.exe"} {
		if path, err := exec.LookPath(name); err == nil {
			return []string{path, "-NoLogo"}
		}
	}
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	return []string{comspec}
}

type conptyTerminal struct {
	console windows.Handle
	process windows.Handle
	in      *os.File // writes go to the console
	out     *os.File // reads come from the console
	once    sync.Once
}

func (t *conptyTerminal) Read(p []byte) (int, error)  { return t.out.Read(p) }
func (t *conptyTerminal) Write(p []byte) (int, error) { return t.in.Write(p) }

func (t *conptyTerminal) Resize(cols, rows uint16) error {
	return windows.ResizePseudoConsole(t.console, windows.Coord{X: int16(cols), Y: int16(rows)})
}

func (t *conptyTerminal) Close() error {
	t.once.Do(func() {
		_ = windows.TerminateProcess(t.process, 1)
		// Closing the console ends the output pipe, so a blocked Read returns.
		windows.ClosePseudoConsole(t.console)
		_ = t.in.Close()
		_ = t.out.Close()
		_ = windows.CloseHandle(t.process)
	})
	return nil
}

func startConPTY(argv []string, dir string, env []string, cols, rows uint16) (terminal, error) {
	// Two pipes: what we write is the console's input, what the console
	// renders arrives on the other.
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		closeHandles(inRead, inWrite)
		return nil, err
	}
	var console windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, inRead, outWrite, 0, &console); err != nil {
		closeHandles(inRead, inWrite, outRead, outWrite)
		return nil, err
	}
	// The console owns its ends now.
	closeHandles(inRead, outWrite)

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(console)
		closeHandles(inWrite, outRead)
		return nil, err
	}
	defer attrs.Delete()
	// The attribute takes the console handle itself as the "pointer" value
	// (as in Microsoft's ConPTY sample), not a pointer to it.
	consoleValue := *(*unsafe.Pointer)(unsafe.Pointer(&console))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, consoleValue, unsafe.Sizeof(console)); err != nil {
		windows.ClosePseudoConsole(console)
		closeHandles(inWrite, outRead)
		return nil, err
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = windows.STARTF_USESTDHANDLES

	cmdLine, err := windows.UTF16PtrFromString(windowsCommandLine(argv))
	if err != nil {
		windows.ClosePseudoConsole(console)
		closeHandles(inWrite, outRead)
		return nil, err
	}
	var dirPtr *uint16
	if dir != "" {
		if dirPtr, err = windows.UTF16PtrFromString(dir); err != nil {
			windows.ClosePseudoConsole(console)
			closeHandles(inWrite, outRead)
			return nil, err
		}
	}
	// Full-screen programs read TERM to pick their escape sequences; ConPTY
	// speaks xterm's.
	envBlock := windowsEnvBlock(append(env, "TERM=xterm-256color"))
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmdLine, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		&envBlock[0], dirPtr, &si.StartupInfo, &pi)
	if err != nil {
		windows.ClosePseudoConsole(console)
		closeHandles(inWrite, outRead)
		return nil, err
	}
	_ = windows.CloseHandle(pi.Thread)
	return &conptyTerminal{
		console: console, process: pi.Process,
		in:  os.NewFile(uintptr(inWrite), "conpty-in"),
		out: os.NewFile(uintptr(outRead), "conpty-out"),
	}, nil
}

func closeHandles(handles ...windows.Handle) {
	for _, h := range handles {
		_ = windows.CloseHandle(h)
	}
}

// windowsCommandLine quotes argv the way CreateProcess expects.
func windowsCommandLine(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = syscall.EscapeArg(a)
	}
	return strings.Join(quoted, " ")
}

// windowsEnvBlock is the UTF-16 environment block: NAME=value entries, each
// NUL-terminated, ending with an extra NUL.
func windowsEnvBlock(env []string) []uint16 {
	var block []uint16
	for _, kv := range env {
		if kv == "" || strings.IndexByte(kv, 0) >= 0 {
			continue
		}
		u, err := windows.UTF16FromString(kv)
		if err != nil {
			continue
		}
		block = append(block, u...)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0)
}
