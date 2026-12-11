package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPSkillEntryValidate(t *testing.T) {
	skill := []byte("---\nname: pdf\ndescription: PDFs\n---\nbody")
	good := MCPSkillEntry{
		URI:         "skill://tools/pdf/SKILL.md",
		Frontmatter: map[string]any{"name": "pdf", "description": "PDFs"},
		Files:       []MCPSkillFile{{URI: "skill://tools/pdf/SKILL.md", Digest: MCPSkillDigest(skill), Size: int64(len(skill))}},
	}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*MCPSkillEntry)
		want   string
	}{
		{"name mismatch", func(e *MCPSkillEntry) { e.Frontmatter = map[string]any{"name": "other", "description": "x"} }, "does not match"},
		{"no SKILL.md suffix", func(e *MCPSkillEntry) { e.URI = "skill://tools/pdf/README.md" }, "/SKILL.md"},
		{"missing SKILL.md in manifest", func(e *MCPSkillEntry) { e.Files[0].URI = "skill://tools/pdf/a.md" }, "does not list SKILL.md"},
		{"outside file", func(e *MCPSkillEntry) {
			e.Files = append(e.Files, MCPSkillFile{URI: "skill://tools/other/a.md", Digest: e.Files[0].Digest})
		}, "outside"},
		{"bad digest", func(e *MCPSkillEntry) { e.Files[0].Digest = "md5:abc" }, "malformed digest"},
		{"too large", func(e *MCPSkillEntry) { e.Files[0].Size = MCPSkillMaxBytes + 1 }, "MiB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := good
			e.Files = append([]MCPSkillFile(nil), good.Files...)
			tt.mutate(&e)
			if err := e.Validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
	if err := VerifyMCPSkillFile(good.Files[0], skill); err != nil {
		t.Fatal(err)
	}
	if err := VerifyMCPSkillFile(good.Files[0], append(skill, 'x')); err == nil {
		t.Fatal("size mismatch must fail")
	}
}

func TestMCPSkillEntryJSON(t *testing.T) {
	var e MCPSkillEntry
	if err := json.Unmarshal([]byte(`{"uri":"skill://a/SKILL.md","frontmatter":{"name":"a","description":"d"},"resources":"dynamic"}`), &e); err != nil || !e.Dynamic {
		t.Fatalf("dynamic = %+v %v", e, err)
	}
	out, _ := json.Marshal(e)
	if !strings.Contains(string(out), `"resources":"dynamic"`) {
		t.Fatalf("marshal = %s", out)
	}
	if err := json.Unmarshal([]byte(`{"uri":"skill://a/SKILL.md","frontmatter":{"name":"a"}}`), &e); err == nil {
		t.Fatal("entry without resources is invalid")
	}
	if err := json.Unmarshal([]byte(`{"uri":"skill://a/SKILL.md","frontmatter":{},"resources":"static"}`), &e); err == nil {
		t.Fatal("unknown resources marker is invalid")
	}
}

func TestParseSkillFrontmatter(t *testing.T) {
	fm, body, err := ParseSkillFrontmatter([]byte("---\r\nname: a\r\ndescription: d\r\nmetadata:\r\n  version: 2\r\n---\r\n# Body\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if body != "# Body\n" {
		t.Fatalf("body = %q", body)
	}
	if !SameSkillFrontmatter(fm, map[string]any{"name": "a", "description": "d", "metadata": map[string]any{"version": 2.0}}) {
		t.Fatalf("frontmatter = %#v", fm)
	}
	if SameSkillFrontmatter(fm, map[string]any{"name": "a", "description": "d"}) {
		t.Fatal("missing field must differ")
	}
	// YAML timestamps match however the server's YAML library rendered them.
	dated, _, err := ParseSkillFrontmatter([]byte("---\nname: a\ndescription: d\ndate: 2024-01-01\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{"2024-01-01", "2024-01-01T00:00:00.000Z"} {
		if !SameSkillFrontmatter(dated, map[string]any{"name": "a", "description": "d", "date": rendered}) {
			t.Errorf("date %q must match %#v", rendered, dated)
		}
	}
	if SameSkillFrontmatter(dated, map[string]any{"name": "a", "description": "d", "date": "2024-01-02"}) {
		t.Error("a different date must differ")
	}
	if fm, body, err := ParseSkillFrontmatter([]byte("---\n---\nonly body")); err != nil || len(fm) != 0 || body != "only body" {
		t.Errorf("empty frontmatter = %#v %q %v", fm, body, err)
	}
	if _, _, err := ParseSkillFrontmatter([]byte("# no frontmatter")); err == nil {
		t.Fatal("missing frontmatter must fail")
	}
}
