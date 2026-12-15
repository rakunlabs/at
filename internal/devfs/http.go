package devfs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// HTTP relay: one HTTP request to a server listening on the space's own
// loopback, made from inside the space. It is how AT reaches an MCP server
// (or any local HTTP service) running in a Developer Space without opening a
// port: the request travels over the same exec channel as every file
// operation, so it works for Docker, Kubernetes and connected computers
// alike, and a space can only ever reach its own 127.0.0.1.
//
// argv: http <port> <method> <path>; stdin is a JSON document
// {"headers": {...}, "body": "..."} (body as text). The answer is
// {"status": n, "headers": {...}, "body": "..."}. Responses are bounded.

const (
	httpRelayMaxBody     = 8 << 20
	httpRelayDialTimeout = 5 * time.Second
	httpRelayTimeout     = 10 * time.Minute
)

type httpRelayRequest struct {
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type httpRelayResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	// Truncated is set when the body exceeded the relay limit.
	Truncated bool `json:"truncated,omitempty"`
}

// relayHTTP runs the http operation.
func relayHTTP(args []string, stdin io.Reader) (any, error) {
	if len(args) < 3 {
		return nil, refuse("missing arguments")
	}
	port, err := strconv.Atoi(args[0])
	if err != nil || port < 1 || port > 65535 {
		return nil, refuse("port must be 1-65535")
	}
	method := strings.ToUpper(args[1])
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		return nil, refuse("method must be GET, POST or DELETE")
	}
	path := args[2]
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n\x00") || strings.HasPrefix(path, "//") {
		return nil, refuse("path must start with a single /")
	}
	var req httpRelayRequest
	if stdin != nil {
		data, err := io.ReadAll(io.LimitReader(stdin, httpRelayMaxBody+1))
		if err != nil {
			return nil, err
		}
		if len(data) > httpRelayMaxBody {
			return nil, refuse("request body too large")
		}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &req); err != nil {
				return nil, refuse("request must be JSON {headers, body}")
			}
		}
	}
	// Loopback only: the address is fixed here, never taken from the caller.
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	if p, err := url.ParseRequestURI(path); err == nil {
		target.Path, target.RawQuery = p.Path, p.RawQuery
	} else {
		return nil, refuse("path is invalid")
	}
	httpReq, err := http.NewRequest(method, target.String(), strings.NewReader(req.Body))
	if err != nil {
		return nil, refuse(err.Error())
	}
	for k, v := range req.Headers {
		switch strings.ToLower(k) {
		case "host", "content-length", "connection", "transfer-encoding":
			continue
		}
		httpReq.Header.Set(k, v)
	}
	client := &http.Client{
		Timeout: httpRelayTimeout,
		Transport: &http.Transport{
			Proxy:                 nil, // never through a proxy: the target is this space's loopback
			DialContext:           (&net.Dialer{Timeout: httpRelayDialTimeout}).DialContext,
			ResponseHeaderTimeout: httpRelayTimeout,
		},
		// Redirects would let a local server point the relay elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, refuse(fmt.Sprintf("nothing answered on port %d in the space: %v", port, err))
	}
	defer resp.Body.Close() //nolint:errcheck
	out := httpRelayResponse{Status: resp.StatusCode, Headers: map[string]string{}}
	for k, v := range resp.Header {
		out.Headers[k] = strings.Join(v, ", ")
	}
	body, err := readRelayBody(resp)
	if err != nil {
		return nil, err
	}
	if len(body) > httpRelayMaxBody {
		body, out.Truncated = body[:httpRelayMaxBody], true
	}
	out.Body = string(body)
	return out, nil
}

// readRelayBody reads the response. An SSE stream (MCP Streamable HTTP may
// answer a POST that way) is read until it delivers a JSON-RPC response —
// the server may keep the stream open after it, so reading to EOF would hang.
func readRelayBody(resp *http.Response) ([]byte, error) {
	limited := io.LimitReader(resp.Body, httpRelayMaxBody+1)
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return io.ReadAll(limited)
	}
	var buf bytes.Buffer
	reader := bufio.NewReader(limited)
	var data strings.Builder
	for {
		line, err := reader.ReadString('\n')
		buf.WriteString(line)
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(trimmed, "data:"):
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " "))
		case trimmed == "":
			// End of an event: stop at the first one that answers a request.
			if isJSONRPCResponse(data.String()) {
				return buf.Bytes(), nil
			}
			data.Reset()
		}
		if err == io.EOF {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func isJSONRPCResponse(text string) bool {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal([]byte(text), &msg) != nil {
		return false
	}
	return len(msg.ID) > 0 && string(msg.ID) != "null" && msg.Method == ""
}
