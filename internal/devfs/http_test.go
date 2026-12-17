package devfs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func relay(t *testing.T, port int, method, path, payload string) (int, map[string]any) {
	t.Helper()
	var out bytes.Buffer
	code := Run(t.TempDir(), []string{"http", "", fmt.Sprint(port), method, path}, strings.NewReader(payload), &out, &bytes.Buffer{})
	var doc map[string]any
	_ = json.Unmarshal(out.Bytes(), &doc)
	return code, doc
}

// TestHTTPRelay: the relay reaches only the space's loopback, passes
// headers and body, stops an SSE answer at its JSON-RPC response, and
// never follows redirects.
func TestHTTPRelay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done() // keeps the stream open, as servers may
		case "/redirect":
			http.Redirect(w, r, "http://example.com/", http.StatusFound)
		default:
			w.Header().Set("X-Seen", r.Header.Get("Authorization")+"|"+r.URL.RawQuery)
			body := new(bytes.Buffer)
			_, _ = body.ReadFrom(r.Body)
			fmt.Fprintf(w, "%s %s", r.Method, body)
		}
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	code, doc := relay(t, port, "POST", "/mcp?x=1", `{"headers":{"Authorization":"Bearer t","Host":"evil"},"body":"hi"}`)
	headers, _ := doc["headers"].(map[string]any)
	if code != 0 || doc["status"] != float64(200) || doc["body"] != "POST hi" || headers["X-Seen"] != "Bearer t|x=1" {
		t.Fatalf("relay: %d %v", code, doc)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		code, doc = relay(t, port, "POST", "/sse", `{}`)
	}()
	<-done
	if code != 0 || !strings.Contains(doc["body"].(string), `"id":1`) {
		t.Fatalf("sse: %d %v", code, doc)
	}
	if code, doc = relay(t, port, "GET", "/redirect", ""); code != 0 || doc["status"] != float64(http.StatusFound) {
		t.Fatalf("redirect followed: %d %v", code, doc)
	}
	for _, bad := range [][]string{{"0", "GET", "/"}, {"80", "PUT", "/"}, {"80", "GET", "//evil/"}, {"80", "GET", "http://evil/"}} {
		var out bytes.Buffer
		if c := Run(t.TempDir(), append([]string{"http", ""}, bad...), nil, &out, &bytes.Buffer{}); c != 3 {
			t.Fatalf("%v accepted: %d %s", bad, c, out.String())
		}
	}
}

// TestHTTPURLRelay: http-url reaches the given URL (not only loopback),
// passes headers and body and refuses bad arguments.
func TestHTTPURLRelay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		w.Header().Set("X-Seen", r.Header.Get("Authorization")+"|"+r.URL.Path)
		fmt.Fprintf(w, "%s %s", r.Method, body)
	}))
	defer srv.Close()

	var out bytes.Buffer
	code := Run(t.TempDir(), []string{"http-url", "", "POST", srv.URL + "/mcp"}, strings.NewReader(`{"headers":{"Authorization":"Bearer r"},"body":"hi"}`), &out, &bytes.Buffer{})
	var doc map[string]any
	_ = json.Unmarshal(out.Bytes(), &doc)
	headers, _ := doc["headers"].(map[string]any)
	if code != 0 || doc["body"] != "POST hi" || headers["X-Seen"] != "Bearer r|/mcp" {
		t.Fatalf("relay: %d %s", code, out.String())
	}
	for _, bad := range [][]string{{"PUT", srv.URL}, {"GET", "ftp://x/"}, {"GET", "http://u:p@x/"}, {"GET"}} {
		var out bytes.Buffer
		if c := Run(t.TempDir(), append([]string{"http-url", ""}, bad...), nil, &out, &bytes.Buffer{}); c != 3 {
			t.Fatalf("%v accepted: %d %s", bad, c, out.String())
		}
	}
	out.Reset()
	if c := Run(t.TempDir(), []string{"http-url", "", "GET", "http://127.0.0.1:1/"}, nil, &out, &bytes.Buffer{}); c != 3 || !strings.Contains(out.String(), "could not reach") {
		t.Fatalf("unreachable: %d %s", c, out.String())
	}
}

// TestHTTPStreamRelay: http-stream writes a JSON head line, then the body
// as it arrives (each chunk before the server writes the next), and refuses
// bad arguments with a single error line.
func TestHTTPStreamRelay(t *testing.T) {
	next := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Seen", r.Header.Get("Authorization")+"|"+r.Method+"|"+r.URL.Path)
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		fmt.Fprintf(w, "data: first %s\n\n", body)
		w.(http.Flusher).Flush()
		<-next // the relay must pass the first chunk on before this one
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- Run(t.TempDir(), []string{"http-stream", "", fmt.Sprint(port), "POST", "/v1/chat/completions"}, strings.NewReader(`{"headers":{"Authorization":"Bearer k"},"body":"hi"}`), pw, &bytes.Buffer{})
		_ = pw.Close()
	}()
	reader := bufio.NewReader(pr)
	head, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal([]byte(head), &doc); err != nil || doc.Status != 200 || doc.Headers["X-Seen"] != "Bearer k|POST|/v1/chat/completions" {
		t.Fatalf("head: %q %v", head, err)
	}
	first, err := reader.ReadString('\n')
	if err != nil || first != "data: first hi\n" {
		t.Fatalf("first chunk not streamed: %q %v", first, err)
	}
	close(next)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "[DONE]") {
		t.Fatalf("rest: %q", rest)
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}

	for _, bad := range [][]string{{"0", "GET", "/"}, {"80", "PUT", "/"}, {"80", "GET", "//evil/"}} {
		var out bytes.Buffer
		if c := Run(t.TempDir(), append([]string{"http-stream", ""}, bad...), nil, &out, &bytes.Buffer{}); c != 3 || !strings.Contains(out.String(), `"error"`) {
			t.Fatalf("%v accepted: %d %s", bad, c, out.String())
		}
	}
}
