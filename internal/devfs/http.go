package devfs

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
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

	// The streaming relay carries model answers: requests may hold images,
	// answers may run for a long time.
	httpStreamMaxRequest  = 32 << 20
	httpStreamMaxResponse = 256 << 20
	httpStreamTimeout     = 60 * time.Minute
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
	httpReq, port, err := relayRequest(args, stdin, httpRelayMaxBody)
	if err != nil {
		return nil, err
	}
	resp, err := relayClient(httpRelayTimeout).Do(httpReq)
	if err != nil {
		return nil, refuse(fmt.Sprintf("nothing answered on port %d in the space: %v", port, err))
	}
	defer resp.Body.Close() //nolint:errcheck
	out := httpRelayResponse{Status: resp.StatusCode, Headers: relayHeaders(resp.Header)}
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

// relayRequest checks argv (<port> <method> <path>) and reads the
// {headers, body} document from stdin into a request to the space's own
// loopback.
func relayRequest(args []string, stdin io.Reader, maxBody int) (*http.Request, int, error) {
	if len(args) < 3 {
		return nil, 0, refuse("missing arguments")
	}
	port, err := strconv.Atoi(args[0])
	if err != nil || port < 1 || port > 65535 {
		return nil, 0, refuse("port must be 1-65535")
	}
	method := strings.ToUpper(args[1])
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		return nil, 0, refuse("method must be GET, POST or DELETE")
	}
	path := args[2]
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n\x00") || strings.HasPrefix(path, "//") {
		return nil, 0, refuse("path must start with a single /")
	}
	var req httpRelayRequest
	if stdin != nil {
		data, err := io.ReadAll(io.LimitReader(stdin, int64(maxBody)+1))
		if err != nil {
			return nil, 0, err
		}
		if len(data) > maxBody {
			return nil, 0, refuse("request body too large")
		}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &req); err != nil {
				return nil, 0, refuse("request must be JSON {headers, body}")
			}
		}
	}
	// Loopback only: the address is fixed here, never taken from the caller.
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	if p, err := url.ParseRequestURI(path); err == nil {
		target.Path, target.RawQuery = p.Path, p.RawQuery
	} else {
		return nil, 0, refuse("path is invalid")
	}
	httpReq, err := http.NewRequest(method, target.String(), strings.NewReader(req.Body))
	if err != nil {
		return nil, 0, refuse(err.Error())
	}
	for k, v := range req.Headers {
		switch strings.ToLower(k) {
		case "host", "content-length", "connection", "transfer-encoding":
			continue
		}
		httpReq.Header.Set(k, v)
	}
	return httpReq, port, nil
}

// relayHTTPURL runs the http-url operation: one request to any http(s) URL,
// made from inside the space. It is how a Developer Space reaches a remote
// MCP server with the space's own network — a computer's LAN, VPN or
// corporate proxy — rather than the AT server's.
//
// argv: http-url <root> <method> <url>; stdin and the answer are the same
// documents as "http". Proxy settings come from the space's environment.
func relayHTTPURL(args []string, stdin io.Reader) (any, error) {
	if len(args) < 2 {
		return nil, refuse("missing arguments")
	}
	method := strings.ToUpper(args[0])
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodDelete:
	default:
		return nil, refuse("method must be GET, POST or DELETE")
	}
	target, err := url.Parse(args[1])
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" || target.User != nil {
		return nil, refuse("url must be an http:// or https:// address without credentials")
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
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: httpRelayTimeout,
			DisableCompression:    true,
		},
		// Go drops Authorization on a redirect to another host.
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		message := fmt.Sprintf("could not reach %s from the space: %v", target.Host, err)
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) || strings.Contains(err.Error(), "certificate signed by unknown authority") {
			message += " (the space has no CA certificates; install them, e.g. apt-get install ca-certificates)"
		}
		return nil, refuse(message)
	}
	defer resp.Body.Close() //nolint:errcheck
	out := httpRelayResponse{Status: resp.StatusCode, Headers: relayHeaders(resp.Header)}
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

func relayClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil, // never through a proxy: the target is this space's loopback
			DialContext:           (&net.Dialer{Timeout: httpRelayDialTimeout}).DialContext,
			ResponseHeaderTimeout: httpRelayTimeout,
			// The body is passed on as it arrives; a transparent gzip
			// decoder would buffer it.
			DisableCompression: true,
		},
		// Redirects would let a local server point the relay elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func relayHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = strings.Join(v, ", ")
	}
	return out
}

// relayHTTPStream runs the http-stream operation: the same request as
// "http", but the answer is passed on as it arrives, so a model server's
// token stream reaches AT live. stdout is one JSON line
// {"status": n, "headers": {...}} followed by the raw body bytes; a refusal
// is a single {"error": ...} line with exit code 3, written before any body.
func relayHTTPStream(args []string, stdin io.Reader, stdout io.Writer) int {
	fail := func(message string) int {
		_ = writeJSON(stdout, map[string]any{"error": message})
		return 3
	}
	httpReq, port, err := relayRequest(args, stdin, httpStreamMaxRequest)
	if err != nil {
		var r *refusal
		if errors.As(err, &r) {
			return fail(r.message)
		}
		return fail(err.Error())
	}
	resp, err := relayClient(httpStreamTimeout).Do(httpReq)
	if err != nil {
		return fail(fmt.Sprintf("nothing answered on port %d in the space: %v", port, err))
	}
	defer resp.Body.Close() //nolint:errcheck
	if err := writeJSON(stdout, map[string]any{"status": resp.StatusCode, "headers": relayHeaders(resp.Header)}); err != nil {
		return 1
	}
	// io.Copy writes each read as it comes; the helper's stdout is not
	// buffered, so every chunk leaves the space at once.
	if _, err := io.Copy(stdout, io.LimitReader(resp.Body, httpStreamMaxResponse)); err != nil {
		return 1
	}
	return 0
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
