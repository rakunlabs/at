package memoryvault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testVault(t *testing.T) (Vault, Scope, Scope) {
	t.Helper()
	return Vault{Base: t.TempDir()}, Scope{Name: "self", Dir: "agents/a1"}, Scope{Name: "shared", Dir: "shared"}
}

func TestNotePath(t *testing.T) {
	tests := []struct {
		name, want string
		ok         bool
	}{
		{"Projects/AT roadmap", "Projects/AT roadmap.md", true},
		{"note.md", "note.md", true},
		{" a / b ", "a/b.md", true},
		{"../escape", "", false},
		{"a/../b", "", false},
		{"/abs", "", false},
		{".hidden", "", false},
		{"a//b", "", false},
		{"bad|name", "", false},
		{"back\\slash", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NotePath(tt.name)
			if (err == nil) != tt.ok || got != tt.want {
				t.Fatalf("NotePath(%q) = %q, %v", tt.name, got, err)
			}
		})
	}
}

func TestWriteMergesFrontmatter(t *testing.T) {
	v, self, _ := testVault(t)
	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	n, created, err := v.Write(self, "People/Ada", "---\ntags: [person]\nrole: engineer\n---\n# Ada\nWorks on [[Projects/AT]].\n", WriteOptions{Now: t1})
	if err != nil || !created {
		t.Fatalf("write: %v created=%v", err, created)
	}
	if n.Title != "Ada" || n.Created != "2026-11-01T10:00:00Z" || len(n.Links) != 1 || n.Links[0] != "Projects/AT" {
		t.Fatalf("note: %+v", n)
	}
	t2 := t1.Add(time.Hour)
	n, created, err = v.Write(self, "People/Ada", "Likes #golang.", WriteOptions{Mode: ModeAppend, Tags: []string{"#team"}, Aliases: []string{"Ada L."}, Now: t2})
	if err != nil || created {
		t.Fatalf("append: %v created=%v", err, created)
	}
	if n.Created != "2026-11-01T10:00:00Z" || n.Updated != "2026-11-01T11:00:00Z" || n.Frontmatter["role"] != "engineer" {
		t.Fatalf("frontmatter after append: %+v", n.Frontmatter)
	}
	if strings.Join(n.Tags, ",") != "person,team,golang" || len(n.Aliases) != 1 {
		t.Fatalf("tags/aliases: %v %v", n.Tags, n.Aliases)
	}
	if !strings.Contains(n.Body, "Works on [[Projects/AT]].\n\nLikes #golang.") {
		t.Fatalf("body: %q", n.Body)
	}
	raw, _ := os.ReadFile(filepath.Join(v.Base, "agents/a1/People/Ada.md"))
	if !strings.HasPrefix(string(raw), "---\naliases:") || !strings.Contains(string(raw), "created: \"2026-11-01T10:00:00Z\"") {
		t.Fatalf("stored file: %s", raw)
	}
}

func TestSearchAndList(t *testing.T) {
	v, self, shared := testVault(t)
	mustWrite(t, v, self, "Deploy notes", "Deploys use **turna** behind nginx. #ops")
	mustWrite(t, v, shared, "Turna", "---\naliases: [proxy]\n---\nTurna is the service proxy.")
	mustWrite(t, v, self, "Unrelated", "Nothing here.")
	scopes := []Scope{self, shared}
	hits, err := v.Search(scopes, "turna", SearchOptions{})
	if err != nil || len(hits) != 2 || hits[0].Name != "Turna" || hits[0].Scope != "shared" {
		t.Fatalf("search: %+v %v", hits, err)
	}
	if !strings.Contains(hits[1].Snippet, "turna") {
		t.Fatalf("snippet: %q", hits[1].Snippet)
	}
	hits, _ = v.Search(scopes, "#ops nginx", SearchOptions{})
	if len(hits) != 1 || hits[0].Name != "Deploy notes" {
		t.Fatalf("tag search: %+v", hits)
	}
	hits, _ = v.Search(scopes, "proxy", SearchOptions{})
	if len(hits) == 0 || hits[0].Name != "Turna" {
		t.Fatalf("alias search: %+v", hits)
	}
	list, total, err := v.List([]Scope{self}, ListOptions{})
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("list: %+v %d %v", list, total, err)
	}
}

func TestLinksAndGraph(t *testing.T) {
	v, self, shared := testVault(t)
	mustWrite(t, v, self, "Projects/AT", "Gateway. See [[Turna|the proxy]] and [[Missing note]].\n```\n[[not a link]]\n```")
	mustWrite(t, v, self, "Ideas", "Improve [[AT#Roadmap]].")
	mustWrite(t, v, shared, "Turna", "Proxy.")
	mustWrite(t, v, self, "Lonely", "No links.")
	scopes := []Scope{self, shared}
	l, err := v.LinksOf(scopes, "self", "Projects/AT")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Outgoing) != 1 || l.Outgoing[0].Scope != "shared" || l.Outgoing[0].Note != "Turna" {
		t.Fatalf("outgoing: %+v", l.Outgoing)
	}
	if len(l.Unresolved) != 1 || l.Unresolved[0] != "Missing note" {
		t.Fatalf("unresolved: %+v", l.Unresolved)
	}
	if len(l.Backlinks) != 1 || l.Backlinks[0].Name != "Ideas" {
		t.Fatalf("backlinks: %+v", l.Backlinks)
	}
	g, err := v.Graph(scopes)
	if err != nil || len(g.Broken) != 1 || len(g.Orphans) != 1 || g.Orphans[0].Name != "Lonely" {
		t.Fatalf("graph: %+v %v", g, err)
	}
}

func TestDailyAndDelete(t *testing.T) {
	v, self, _ := testVault(t)
	loc, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 16, 7, 5, 0, 0, time.UTC)
	if _, err := v.AppendDaily(self, "Fixed channel history", now, loc); err != nil {
		t.Fatal(err)
	}
	n, err := v.AppendDaily(self, "Started memory vault\nwith tests", now.Add(time.Minute), loc)
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != "daily/2026-11-16" || !strings.Contains(n.Body, "# 2026-11-16 Monday\n\n- 10:05 Fixed channel history\n- 10:06 Started memory vault\n  with tests") {
		t.Fatalf("daily: %q", n.Body)
	}
	if err := v.Delete(self, "daily/2026-11-16"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(v.Base, "agents/a1/daily")); !os.IsNotExist(err) {
		t.Fatalf("empty folder kept: %v", err)
	}
	if _, err := v.Read(self, "daily/2026-11-16"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read deleted: %v", err)
	}
}

func TestSymlinkEscapeRefused(t *testing.T) {
	v, self, _ := testVault(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(v.Base, "agents/a1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if _, err := v.Read(self, "link/secret"); err == nil {
		t.Fatal("read through symlink escaped the scope")
	}
	if _, _, err := v.Write(self, "link/new", "x", WriteOptions{}); err == nil {
		t.Fatal("write through symlink escaped the scope")
	}
}

func mustWrite(t *testing.T, v Vault, s Scope, name, content string) {
	t.Helper()
	if _, _, err := v.Write(s, name, content, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
}
