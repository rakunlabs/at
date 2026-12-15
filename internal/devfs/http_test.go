package devfs

import (
	"bytes"
	"encoding/json"
	"fmt"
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
