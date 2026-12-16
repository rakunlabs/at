package devfs

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// streamHead splits a streamed answer into its JSON head and payload.
func streamHead(t *testing.T, out []byte) (map[string]any, []byte) {
	t.Helper()
	line, rest, ok := bytes.Cut(out, []byte("\n"))
	if !ok {
		t.Fatalf("no head line in %q", out)
	}
	var head map[string]any
	if err := json.Unmarshal(line, &head); err != nil {
		t.Fatalf("head is not JSON: %q", line)
	}
	return head, rest
}

func TestCatStreamsRanges(t *testing.T) {
	workspace, _ := fixture(t)
	var out, errOut bytes.Buffer
	if code := Run(workspace, []string{"cat", "proj", "README.md"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("cat exit %d: %s", code, errOut.String())
	}
	head, body := streamHead(t, out.Bytes())
	if string(body) != "hello\nworld\n" || head["size"].(float64) != 12 {
		t.Fatalf("head=%v body=%q", head, body)
	}

	out.Reset()
	Run(workspace, []string{"cat", "proj", "README.md", "6", "5"}, nil, &out, &errOut)
	head, body = streamHead(t, out.Bytes())
	if string(body) != "world" || head["offset"].(float64) != 6 || head["length"].(float64) != 5 {
		t.Fatalf("range head=%v body=%q", head, body)
	}

	out.Reset()
	Run(workspace, []string{"cat", "proj", "README.md", "6", "999"}, nil, &out, &errOut)
	if _, body = streamHead(t, out.Bytes()); string(body) != "world\n" {
		t.Fatalf("clipped range body=%q", body)
	}

	for _, refused := range [][]string{
		{"cat", "proj", "escape/host-secret.txt"},
		{"cat", "proj", "src"},
		{"cat", "proj", "README.md", "100"},
		{"cat", "proj", "README.md", "-1"},
	} {
		out.Reset()
		if code := Run(workspace, refused, nil, &out, &errOut); code != 3 {
			t.Errorf("%v: exit %d, want a refusal: %s", refused, code, out.String())
		}
	}
}

func TestZipFolderKeepsLinksAsLinks(t *testing.T) {
	workspace, _ := fixture(t)
	var out, errOut bytes.Buffer
	if code := Run(workspace, []string{"zip", "proj", "src"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("zip exit %d: %s", code, errOut.String())
	}
	head, body := streamHead(t, out.Bytes())
	if head["name"] != "src" {
		t.Fatalf("head=%v", head)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]*zip.File{}
	for _, f := range zr.File {
		names[f.Name] = f
	}
	for _, want := range []string{"src/main.go", "src/a.txt", "src/B.txt", "src/up-link"} {
		if names[want] == nil {
			t.Errorf("archive lacks %s (has %v)", want, names)
		}
	}
	if link := names["src/up-link"]; link != nil && link.Mode()&os.ModeSymlink == 0 {
		t.Errorf("up-link was followed instead of stored as a link")
	}
	for name := range names {
		if strings.Contains(name, "README") || strings.Contains(name, "host-secret") {
			t.Errorf("archive escaped the folder: %s", name)
		}
	}

	out.Reset()
	if code := Run(workspace, []string{"zip", "proj", "escape"}, nil, &out, &errOut); code != 3 {
		t.Fatalf("zipping a link out of the project: exit %d %s", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, "proj")); err != nil {
		t.Fatal(err)
	}
}
