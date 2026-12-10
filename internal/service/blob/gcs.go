package blob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/gcp"
)

// The GCS backend speaks the Cloud Storage JSON API over net/http, keeping the
// repository free of the cloud SDK like the S3 backend. Its layout follows
// turna's filemanager GCS backend: objects live below an optional prefix, and
// folders are only name prefixes. Turna keeps an empty folder with a zero-byte
// "<folder>/" object; such objects are skipped in listings so a bucket shared
// with turna browses cleanly.

const (
	gcsDefaultEndpoint      = "https://storage.googleapis.com"
	gcsErrorBodyMaxBytes    = 4096
	gcsResponseHeaderTimout = 60 * time.Second
)

type gcsStore struct {
	base   string
	bucket string
	tokens oauth2.TokenSource // nil: unauthenticated (emulator)
	client *http.Client
}

// Settings are re-read and a Store is built per request, so token sources are
// cached by credential + endpoint; otherwise every request would mint a token.
var (
	gcsTokenMu    sync.Mutex
	gcsTokenCache = map[string]oauth2.TokenSource{}
)

func gcsTokenSource(credentialsJSON string) (oauth2.TokenSource, error) {
	sum := sha256.Sum256([]byte(credentialsJSON))
	key := hex.EncodeToString(sum[:])
	gcsTokenMu.Lock()
	defer gcsTokenMu.Unlock()
	if ts, ok := gcsTokenCache[key]; ok {
		return ts, nil
	}
	// The token source refreshes for the life of the process, so it must not
	// hold a request context.
	ts, err := gcp.TokenSource(context.Background(), credentialsJSON, nil)
	if err != nil {
		return nil, fmt.Errorf("gcs credentials: %w", err)
	}
	ts = oauth2.ReuseTokenSource(nil, ts)
	if len(gcsTokenCache) > 32 {
		clear(gcsTokenCache)
	}
	gcsTokenCache[key] = ts
	return ts, nil
}

func newGCS(s service.MediaGCSSettings) (*gcsStore, error) {
	if s.Bucket == "" {
		return nil, errors.New("gcs storage requires a bucket")
	}
	base := gcsDefaultEndpoint
	if s.Endpoint != "" {
		base = strings.TrimRight(s.Endpoint, "/")
	}
	var tokens oauth2.TokenSource
	if s.CredentialsJSON != "" || s.Endpoint == "" {
		ts, err := gcsTokenSource(s.CredentialsJSON)
		if err != nil {
			return nil, err
		}
		tokens = ts
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = gcsResponseHeaderTimout
	return &gcsStore{base: base, bucket: s.Bucket, tokens: tokens, client: &http.Client{Transport: transport}}, nil
}

func (g *gcsStore) bucketURL() string {
	return g.base + "/storage/v1/b/" + url.PathEscape(g.bucket)
}

// objectURL escapes "/" in the object name too, as the JSON API requires.
func (g *gcsStore) objectURL(key string) string {
	return g.bucketURL() + "/o/" + url.PathEscape(key)
}

func (g *gcsStore) Put(ctx context.Context, key, contentType string, data []byte) error {
	return g.PutReader(ctx, key, contentType, bytes.NewReader(data), int64(len(data)), "")
}

// PutReader is a single-request media upload: the object appears atomically
// when the body completes, and a cancelled context commits nothing.
func (g *gcsStore) PutReader(ctx context.Context, key, contentType string, reader io.Reader, size int64, _ string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if size < 0 {
		return errors.New("gcs upload requires a non-negative size")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return g.upload(ctx, key, contentType, reader, size)
}

// upload takes an already validated object name.
func (g *gcsStore) upload(ctx context.Context, name, contentType string, reader io.Reader, size int64) error {
	q := url.Values{"uploadType": {"media"}, "name": {name}}
	resp, err := g.do(ctx, http.MethodPost, g.base+"/upload/storage/v1/b/"+url.PathEscape(g.bucket)+"/o?"+q.Encode(), reader, size, contentType)
	if err != nil {
		return err
	}
	return gcsDrain(resp)
}

func (g *gcsStore) Get(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if err := ValidateKey(key); err != nil {
		return nil, "", err
	}
	resp, err := g.do(ctx, http.MethodGet, g.objectURL(key)+"?alt=media", nil, 0, "")
	if err != nil {
		return nil, "", err
	}
	return resp.Body, resp.Header.Get("Content-Type"), nil
}

func (g *gcsStore) Delete(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	return g.deleteObject(ctx, key)
}

// deleteObject takes an already validated object name; missing is fine.
func (g *gcsStore) deleteObject(ctx context.Context, name string) error {
	resp, err := g.do(ctx, http.MethodDelete, g.objectURL(name), nil, 0, "")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return gcsDrain(resp)
}

// Check lists at most one object. It needs only storage.objects.list, which
// an object-admin service account has, unlike buckets.get.
func (g *gcsStore) Check(ctx context.Context) error {
	resp, err := g.do(ctx, http.MethodGet, g.bucketURL()+"/o?maxResults=1&fields=kind", nil, 0, "")
	if err != nil {
		return err
	}
	return gcsDrain(resp)
}

func (g *gcsStore) ListDirectory(ctx context.Context, prefix string) ([]Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := validateDirectoryPrefix(prefix); err != nil {
		return nil, err
	}
	entries := make([]Entry, 0)
	token := ""
	seen := map[string]bool{}
	for {
		q := url.Values{
			"prefix": {prefix}, "delimiter": {"/"}, "maxResults": {"1000"},
			"fields": {"items(name,size,updated),prefixes,nextPageToken"},
		}
		if token != "" {
			q.Set("pageToken", token)
		}
		resp, err := g.do(ctx, http.MethodGet, g.bucketURL()+"/o?"+q.Encode(), nil, 0, "")
		if err != nil {
			return nil, err
		}
		var result struct {
			Items []struct {
				Name    string    `json:"name"`
				Size    string    `json:"size"`
				Updated time.Time `json:"updated"`
			} `json:"items"`
			Prefixes      []string `json:"prefixes"`
			NextPageToken string   `json:"nextPageToken"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&result)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode GCS directory: %w", err)
		}
		for _, item := range result.Items {
			name := strings.TrimPrefix(item.Name, prefix)
			// name == "" is a turna-style "<folder>/" marker of this folder.
			if !strings.HasPrefix(item.Name, prefix) || name == "" || strings.Contains(name, "/") || ValidateKey(item.Name) != nil {
				continue
			}
			size, _ := strconv.ParseInt(item.Size, 10, 64)
			entries = append(entries, Entry{Key: item.Name, Size: size, Modified: item.Updated})
		}
		for _, p := range result.Prefixes {
			key := strings.TrimSuffix(p, "/")
			name := strings.TrimPrefix(key, prefix)
			if !strings.HasPrefix(key, prefix) || name == "" || strings.Contains(name, "/") || ValidateKey(key) != nil {
				continue
			}
			entries = append(entries, Entry{Key: key, IsDir: true})
		}
		if len(entries) > directoryLimit {
			return nil, errors.New("storage directory exceeds 10000 entries; use a narrower directory")
		}
		if result.NextPageToken == "" {
			return entries, nil
		}
		if seen[result.NextPageToken] || len(seen) >= 100 {
			return nil, errors.New("GCS directory pagination limit exceeded")
		}
		seen[result.NextPageToken] = true
		token = result.NextPageToken
	}
}

type gcsStatusError struct {
	code    int
	message string
}

func (e *gcsStatusError) Error() string { return e.message }

func (e *gcsStatusError) Unwrap() error {
	switch e.code {
	case http.StatusNotFound:
		return fs.ErrNotExist
	case http.StatusForbidden, http.StatusUnauthorized:
		return fs.ErrPermission
	}
	return nil
}

func (g *gcsStore) do(ctx context.Context, method, rawURL string, body io.Reader, size int64, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("build gcs request: %w", err)
	}
	if body != nil {
		req.ContentLength = size
		// A zero length with a non-nil body is sent chunked; GCS uploads
		// need an explicit Content-Length: 0.
		if size == 0 {
			req.Body = http.NoBody
			req.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if g.tokens != nil {
		token, err := g.tokens.Token()
		if err != nil {
			return nil, fmt.Errorf("gcs token: %w", err)
		}
		token.SetAuthHeader(req)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gcs %s: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close() //nolint:errcheck
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, gcsErrorBodyMaxBytes))
		message := fmt.Sprintf("gcs %s %s: %s", method, req.URL.EscapedPath(), resp.Status)
		var parsed struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(detail, &parsed) == nil && parsed.Error.Message != "" {
			message += ": " + parsed.Error.Message
		} else if trimmed := strings.TrimSpace(string(detail)); trimmed != "" {
			message += ": " + trimmed
		}
		return nil, &gcsStatusError{code: resp.StatusCode, message: message}
	}
	return resp, nil
}

func gcsDrain(resp *http.Response) error {
	defer resp.Body.Close() //nolint:errcheck
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, gcsErrorBodyMaxBytes)); err != nil {
		return fmt.Errorf("drain gcs response: %w", err)
	}
	return nil
}
