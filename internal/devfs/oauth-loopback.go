package devfs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// OAuth loopback sign-in (RFC 8252 §7.3), run on the computer itself.
//
// AT asks the helper to receive one OAuth redirect on the computer's own
// 127.0.0.1 and to open the sign-in page in that computer's browser, so a
// person sitting at the computer (or reaching its desktop) signs in on a
// network AT's page cannot reach. Only the authorization code leaves the
// computer; AT exchanges it through the space as before.
//
// Protocol (stdout is one JSON object per line):
//
//	stdin  {"timeout_seconds": 600}
//	stdout {"port": 43123}
//	stdin  {"state": "...", "open": "https://issuer/authorize?..."}
//	stdout {"opened": true} | {"opened": false, "error": "..."}
//	stdout {"code": "...", "state": "..."} | {"error": "access_denied"} — last line
const (
	oauthLoopbackPath       = "/callback"
	oauthLoopbackMaxTimeout = 15 * time.Minute
)

// OpenURL opens a URL in the computer's default browser. Tests replace it.
var OpenURL = openURL

func openURL(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

type oauthLoopbackResult struct {
	Code  string `json:"code,omitempty"`
	State string `json:"state,omitempty"`
	Error string `json:"error,omitempty"`
}

// runOAuthLoopback runs the oauth-loopback operation.
func runOAuthLoopback(stdin io.Reader, stdout io.Writer) int {
	in := bufio.NewReader(stdin)
	fail := func(message string) int {
		_ = writeJSON(stdout, oauthLoopbackResult{Error: message})
		return 3
	}
	var setup struct {
		TimeoutSeconds int `json:"timeout_seconds"`
	}
	if line, err := in.ReadBytes('\n'); err != nil && len(line) == 0 {
		return fail("missing setup")
	} else if json.Unmarshal(line, &setup) != nil {
		return fail("setup must be JSON")
	}
	// The state is known only once AT has built the authorization URL
	// (which needs the port), so it arrives with the open request. Until
	// then no redirect is accepted.
	var stateMu sync.Mutex
	expected := ""
	expectedState := func() string {
		stateMu.Lock()
		defer stateMu.Unlock()
		return expected
	}
	timeout := time.Duration(setup.TimeoutSeconds) * time.Second
	if timeout <= 0 || timeout > oauthLoopbackMaxTimeout {
		timeout = 10 * time.Minute
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail("cannot listen on 127.0.0.1: " + err.Error())
	}
	defer listener.Close() //nolint:errcheck
	result := make(chan oauthLoopbackResult, 1)
	var once sync.Once
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			// Anything else on this port (a favicon, a stray tab) is ignored;
			// only the redirect carrying this sign-in's state counts.
			if want := expectedState(); r.URL.Path != oauthLoopbackPath || want == "" || q.Get("state") != want {
				http.NotFound(w, r)
				return
			}
			res := oauthLoopbackResult{Code: q.Get("code"), State: q.Get("state")}
			message := "Signed in. You can close this tab and return to AT."
			if e := q.Get("error"); e != "" || res.Code == "" {
				res = oauthLoopbackResult{Error: oauthErrorCode(e)}
				message = "The sign-in was not completed (" + res.Error + "). You can close this tab."
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			_, _ = fmt.Fprintf(w, "<!DOCTYPE html><meta charset=utf-8><title>AT sign-in</title><p>%s</p>", html.EscapeString(message))
			once.Do(func() { result <- res })
		}),
	}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()

	if err := writeJSON(stdout, map[string]int{"port": listener.Addr().(*net.TCPAddr).Port}); err != nil {
		return 1
	}

	// The open request may arrive any time; AT closing stdin ends the wait.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			line, err := in.ReadBytes('\n')
			if len(line) > 0 {
				var req struct {
					State string `json:"state"`
					Open  string `json:"open"`
				}
				if json.Unmarshal(line, &req) == nil && req.Open != "" {
					if len(req.State) < 16 || len(req.State) > 512 {
						_ = writeJSON(stdout, map[string]any{"opened": false, "error": "a sign-in state is required"})
						continue
					}
					stateMu.Lock()
					expected = req.State
					stateMu.Unlock()
					_ = writeJSON(stdout, openForSignIn(req.Open))
				}
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case res := <-result:
		if err := writeJSON(stdout, res); err != nil {
			return 1
		}
		return 0
	case <-closed:
		return fail("cancelled")
	case <-time.After(timeout):
		return fail("timeout")
	}
}

// openForSignIn opens an authorization URL; only http(s) is ever handed to
// the system's URL handler.
func openForSignIn(raw string) map[string]any {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(raw, " \r\n\x00") {
		return map[string]any{"opened": false, "error": "not an http(s) URL"}
	}
	if err := OpenURL(u.String()); err != nil {
		message := err.Error()
		if errors.Is(err, exec.ErrNotFound) {
			message = "no browser opener on this computer (xdg-open, open or rundll32)"
		}
		return map[string]any{"opened": false, "error": message}
	}
	return map[string]any{"opened": true}
}

func oauthErrorCode(code string) string {
	if code == "" {
		return "no code"
	}
	if len(code) > 64 {
		return "error"
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r == '_') { //nolint:staticcheck // QF1001: readable
			return "error"
		}
	}
	return code
}
