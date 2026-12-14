package server

import (
	"strings"
	"testing"
)

func TestDeveloperLooseReplace(t *testing.T) {
	for _, tc := range []struct {
		name, content, old, new, want string
		ok                            bool
	}{
		{"trailing spaces in file", "a\nb  \nc\n", "b\nc", "B\nC", "a\nB\nC\n", true},
		{"trailing spaces in old_text", "a\nb\nc\n", "b   \nc", "X", "a\nX\n", true},
		{"crlf file keeps crlf", "a\r\nb\r\nc\r\n", "a\nb\n", "x\ny\n", "x\r\ny\r\nc\r\n", true},
		{"two places is ambiguous", "b \nb\n", "b", "x", "", false},
		{"indentation differs is not applied", "\tfoo()\n", "    foo()", "bar()", "", false},
		{"blank old_text never matches", "a\n\nb\n", "\n", "x", "", false},
	} {
		got, ok := developerLooseReplace(tc.content, tc.old, tc.new)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: got %q %v, want %q %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestDeveloperEditNotFoundShowsTheFileLines(t *testing.T) {
	content := "func a() {\n\tif x {\n\t\treturn 1\n\t}\n}\n"
	err := developerEditNotFound("a.go", content, "  if x {\n    return 1\n  }")
	msg := err.Error()
	if !strings.Contains(msg, "lines 2-4") || !strings.Contains(msg, `\t\treturn 1`) {
		t.Fatalf("indentation hint = %q", msg)
	}
	err = developerEditNotFound("a.go", content, "if x {\n\t\treturn 2\n")
	if msg := err.Error(); !strings.Contains(msg, "first line appears at line 2") || strings.Contains(msg, "lines 2") {
		t.Fatalf("partial hint = %q", msg)
	}
	if msg := developerEditNotFound("a.go", content, "nothing here").Error(); !strings.Contains(msg, "was not found in a.go.") {
		t.Fatalf("plain = %q", msg)
	}
}

func TestDeveloperSearchText(t *testing.T) {
	var many []developerSearchMatch
	for i := range 500 {
		many = append(many, developerSearchMatch{Path: "f" + string(rune('a'+i%3)) + ".go", Line: i + 1, Text: "x"})
	}
	got := developerSearchText(many, false, "", 0)
	if n := strings.Count(got, "\n"); n != developerSearchDefaultMatches+1 || !strings.Contains(got, "[300 more matches not shown") {
		t.Fatalf("default limit: %d lines, tail %q", n, got[len(got)-120:])
	}
	if got := developerSearchText(many[:5], true, "", 10); !strings.Contains(got, "[0+ more matches") {
		t.Fatalf("truncated note missing: %q", got)
	}
	files := developerSearchText(many, false, "files", 0)
	if files != "fa.go (167)\nfb.go (167)\nfc.go (166)\n" {
		t.Fatalf("files mode = %q", files)
	}
	long := []developerSearchMatch{}
	for i := range 1000 {
		long = append(long, developerSearchMatch{Path: "p.go", Line: i, Text: strings.Repeat("y", 300)})
	}
	if got := developerSearchText(long, false, "", 1000); len(got) > developerListingMaxBytes+1000 {
		t.Fatalf("byte budget ignored: %d bytes", len(got))
	}
	if developerSearchText(nil, false, "", 0) != "no matches" {
		t.Fatal("empty search")
	}
}

func TestDeveloperFolderListing(t *testing.T) {
	got := developerFolderListing("src", []developerFolderEntry{
		{Name: "lib", Type: "dir"}, {Name: "main.go", Type: "file", Size: 42}, {Name: "link", Type: "symlink"},
	}, false)
	for _, want := range []string{"src is a folder", "lib/\n", "main.go (42 bytes)\n", "link (symlink)\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("listing %q lacks %q", got, want)
		}
	}
	if got := developerFolderListing("empty", nil, false); !strings.Contains(got, "(empty)") {
		t.Fatalf("empty listing = %q", got)
	}
}
