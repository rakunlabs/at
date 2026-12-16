package server

import "testing"

func TestParseByteRange(t *testing.T) {
	tests := []struct {
		header         string
		offset, length int64
		ok             bool
	}{
		{"bytes=0-99", 0, 100, true},
		{"bytes=100-", 100, -1, true},
		{"bytes=-500", 0, -1, false},
		{"bytes=0-1,5-6", 0, -1, false},
		{"bytes=9-3", 0, -1, false},
		{"items=0-1", 0, -1, false},
		{"", 0, -1, false},
	}
	for _, tt := range tests {
		t.Run(tt.header, func(t *testing.T) {
			offset, length, ok := parseByteRange(tt.header)
			if offset != tt.offset || length != tt.length || ok != tt.ok {
				t.Fatalf("got (%d, %d, %v), want (%d, %d, %v)", offset, length, ok, tt.offset, tt.length, tt.ok)
			}
		})
	}
}

func TestDeveloperContentTypeNeverServesScript(t *testing.T) {
	for path, want := range map[string]string{
		"a.png":   "image/png",
		"a.mp4":   "video/mp4",
		"a.pdf":   "application/pdf",
		"a.svg":   "application/octet-stream",
		"a.html":  "application/octet-stream",
		"a.js":    "application/octet-stream",
		"noext":   "application/octet-stream",
		"a.xhtml": "application/octet-stream",
	} {
		if got := developerContentType(path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}
