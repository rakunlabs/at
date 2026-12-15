// Package devmachine connects a person's own computer to AT as a Developer
// Space backend.
//
// The computer runs `at machine connect`. The agent keeps one outbound
// WebSocket to AT (so the computer needs no open port, NAT rule or fixed
// address) and multiplexes it with yamux: AT opens one stream per command,
// terminal or file operation, and the agent answers it. AT is the yamux client
// and the agent the server, so only AT can start work.
//
// Every stream starts with a JSON Request line, followed by frames. Paths in
// a request use the space's virtual root /workspace; the agent maps them onto
// the folder it shares, so the rest of AT (devfs, Git, dev_bash) works the
// same as in a container.
package devmachine

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Protocol is the wire version. A change that an older peer cannot follow
// bumps it; the server refuses agents with another major version.
const Protocol = 1

// VirtualRoot is the path the server uses for the space root.
const VirtualRoot = "/workspace"

// HelperCommand as argv[0] runs the embedded at-devfs file helper inside the
// agent process, so the computer needs no python3 or helper binary.
const HelperCommand = "at-devfs"

const (
	OpExec   = "exec"
	OpAttach = "attach"
	OpInfo   = "info"
)

// Request opens a stream.
type Request struct {
	Op      string            `json:"op"`
	Argv    []string          `json:"argv,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	WorkDir string            `json:"work_dir,omitempty"`
	// Root is the space's folder relative to the shared folder ("" = all).
	Root string `json:"root,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// Hello is the agent's first message after the WebSocket upgrade.
type Hello struct {
	Protocol     int    `json:"protocol"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Hostname     string `json:"hostname"`
	AgentVersion string `json:"agent_version"`
	DefaultRoot  string `json:"default_root"`
}

// Frame types.
const (
	FrameStdin    byte = 'i' // data for the process
	FrameStdinEOF byte = 'I' // no more input
	FrameStdout   byte = 'o'
	FrameStderr   byte = 'e'
	FrameExit     byte = 'x' // 4-byte big-endian exit code; last frame
	FrameError    byte = 'E' // the request could not run; last frame
	FrameResize   byte = 'r' // 2+2 bytes cols, rows
	FrameInfo     byte = 'n' // JSON Hello answering OpInfo
)

// MaxFrame bounds one frame's payload.
const MaxFrame = 1 << 20

// FrameWriter writes frames to a stream from several goroutines.
type FrameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func NewFrameWriter(w io.Writer) *FrameWriter { return &FrameWriter{w: w} }

func (f *FrameWriter) Write(kind byte, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		chunk := payload
		if len(chunk) > MaxFrame {
			chunk = chunk[:MaxFrame]
		}
		var head [5]byte
		head[0] = kind
		binary.BigEndian.PutUint32(head[1:], uint32(len(chunk)))
		if _, err := f.w.Write(head[:]); err != nil {
			return err
		}
		if len(chunk) > 0 {
			if _, err := f.w.Write(chunk); err != nil {
				return err
			}
		}
		payload = payload[len(chunk):]
		if len(payload) == 0 {
			return nil
		}
	}
}

func (f *FrameWriter) Exit(code int) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	return f.Write(FrameExit, b[:])
}

func (f *FrameWriter) Resize(cols, rows uint16) error {
	var b [4]byte
	binary.BigEndian.PutUint16(b[:2], cols)
	binary.BigEndian.PutUint16(b[2:], rows)
	return f.Write(FrameResize, b[:])
}

// StreamWriter turns writes into frames of one kind (stdout, stderr).
type StreamWriter struct {
	F    *FrameWriter
	Kind byte
}

func (s StreamWriter) Write(p []byte) (int, error) {
	if err := s.F.Write(s.Kind, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// ReadFrame reads one frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes exceeds the limit", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return head[0], payload, nil
}

func ExitCode(payload []byte) int {
	if len(payload) < 4 {
		return -1
	}
	return int(int32(binary.BigEndian.Uint32(payload)))
}

func ResizeSize(payload []byte) (uint16, uint16, bool) {
	if len(payload) < 4 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(payload[:2]), binary.BigEndian.Uint16(payload[2:]), true
}

// WriteRequest sends the request line that opens a stream.
func WriteRequest(w io.Writer, req Request) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(data) > MaxFrame {
		return errors.New("request too large")
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(data)))
	if _, err := w.Write(head[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// ReadRequest reads the request line.
func ReadRequest(r io.Reader) (Request, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return Request{}, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n > MaxFrame {
		return Request{}, errors.New("request too large")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return Request{}, err
	}
	var req Request
	err := json.Unmarshal(data, &req)
	return req, err
}
