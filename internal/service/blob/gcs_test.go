package blob

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// fakeGCS implements the slice of the Cloud Storage JSON API the backend uses.
type fakeGCS struct {
	mu      sync.Mutex
	objects map[string][]byte
	auth    []string
}

func (f *fakeGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	path := r.URL.EscapedPath()
	switch {
	case r.Method == http.MethodPost && path == "/upload/storage/v1/b/bkt/o":
		if r.URL.Query().Get("uploadType") != "media" {
			http.Error(w, "bad upload type", 400)
			return
		}
		if len(r.TransferEncoding) > 0 || r.ContentLength < 0 {
			http.Error(w, "upload without Content-Length", 411)
			return
		}
		data, _ := io.ReadAll(r.Body)
		f.objects[r.URL.Query().Get("name")] = data
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodGet && path == "/storage/v1/b/bkt/o":
		prefix, delim := r.URL.Query().Get("prefix"), r.URL.Query().Get("delimiter")
		type item struct {
			Name    string `json:"name"`
			Size    string `json:"size"`
			Updated string `json:"updated"`
		}
		out := struct {
			Items    []item   `json:"items"`
			Prefixes []string `json:"prefixes"`
		}{}
		seen := map[string]bool{}
		for name, data := range f.objects {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			rest := strings.TrimPrefix(name, prefix)
			if i := strings.Index(rest, delim); delim != "" && i >= 0 {
				p := prefix + rest[:i+1]
				if !seen[p] {
					seen[p] = true
					out.Prefixes = append(out.Prefixes, p)
				}
				continue
			}
			out.Items = append(out.Items, item{Name: name, Size: strconv.Itoa(len(data)), Updated: time.Now().UTC().Format(time.RFC3339)})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(path, "/storage/v1/b/bkt/o/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(path, "/storage/v1/b/bkt/o/"))
		data, ok := f.objects[name]
		if !ok {
			http.Error(w, `{"error":{"message":"No such object"}}`, http.StatusNotFound)
			return
		}
		if r.Method == http.MethodDelete {
			delete(f.objects, name)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Query().Get("alt") != "media" {
			http.Error(w, "metadata not faked", 400)
			return
		}
		_, _ = w.Write(data)
	default:
		http.Error(w, "unexpected "+r.Method+" "+path, 400)
	}
}

func TestGCSStoreRoundTrip(t *testing.T) {
	fake := &fakeGCS{objects: map[string][]byte{"files/docs/": {}}} // turna-style folder marker
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ctx := context.Background()

	store, err := New(service.MediaSettings{Version: 1, Backend: service.MediaBackendGCS, GCS: service.MediaGCSSettings{Bucket: "bkt", Endpoint: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatalf("check: %v", err)
	}
	if err := store.Put(ctx, "files/docs/a b+c.txt", "text/plain", []byte("hello")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := store.Put(ctx, "files/docs/sub/x.bin", "", []byte("x")); err != nil {
		t.Fatal(err)
	}
	folders := store.(FolderStore)
	if err := folders.CreateFolder(ctx, "files/empty"); err != nil {
		t.Fatalf("create folder: %v", err)
	}
	if _, ok := fake.objects["files/empty/"]; !ok {
		t.Fatalf("folder marker not written: %v", fake.objects)
	}
	if entries, err := store.(DirectoryLister).ListDirectory(ctx, "files/empty/"); err != nil || len(entries) != 0 {
		t.Fatalf("empty folder lists its marker: %v %v", entries, err)
	}
	if err := folders.DeleteFolderMarker(ctx, "files/empty"); err != nil {
		t.Fatal(err)
	}
	if err := folders.DeleteFolderMarker(ctx, "files/empty"); err != nil {
		t.Fatalf("marker delete is not idempotent: %v", err)
	}
	reader, _, err := store.Get(ctx, "files/docs/a b+c.txt")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	data, _ := io.ReadAll(reader)
	_ = reader.Close()
	if string(data) != "hello" {
		t.Fatalf("got %q", data)
	}

	entries, err := store.(DirectoryLister).ListDirectory(ctx, "files/docs/")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Key+map[bool]string{true: "/", false: ""}[e.IsDir])
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "files/docs/a b+c.txt,files/docs/sub/" {
		t.Fatalf("listing: %v", names)
	}

	if _, _, err := store.Get(ctx, "files/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing object: %v", err)
	}
	if err := store.Delete(ctx, "files/docs/a b+c.txt"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "files/docs/a b+c.txt"); err != nil {
		t.Fatalf("delete is not idempotent: %v", err)
	}
	for _, header := range fake.auth {
		if header != "" {
			t.Fatalf("emulator endpoint without a key must not send credentials, got %q", header)
		}
	}
}

func TestGCSSettingsValidation(t *testing.T) {
	base := service.MediaSettings{Version: 1, Backend: service.MediaBackendGCS}
	cases := map[string]service.MediaGCSSettings{
		"no bucket":      {},
		"bucket slash":   {Bucket: "a/b"},
		"endpoint path":  {Bucket: "bkt", Endpoint: "https://x/y"},
		"external creds": {Bucket: "bkt", CredentialsJSON: `{"type":"external_account"}`},
		"not json":       {Bucket: "bkt", CredentialsJSON: "nope"},
	}
	for name, gcs := range cases {
		s := base
		s.GCS = gcs
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := base
	s.GCS = service.MediaGCSSettings{Bucket: "bkt", Prefix: "/at/"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := s.Normalized().ObjectPrefix(); got != "at/" {
		t.Fatalf("prefix %q", got)
	}
}
