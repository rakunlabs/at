package service

import "testing"

func TestValidDeveloperBranch(t *testing.T) {
	tests := []struct {
		branch string
		valid  bool
	}{
		{branch: "feature/storage", valid: true},
		{branch: "release-1.2", valid: true},
		{branch: "-force"},
		{branch: "main:evil"},
		{branch: "refs//heads"},
		{branch: "topic.lock"},
		{branch: "topic@{1}"},
		{branch: "topic..other"},
		{branch: "@"},
	}
	for _, tt := range tests {
		t.Run(tt.branch, func(t *testing.T) {
			if got := ValidDeveloperBranch(tt.branch); got != tt.valid {
				t.Fatalf("ValidDeveloperBranch(%q) = %v, want %v", tt.branch, got, tt.valid)
			}
		})
	}
}

func TestValidateDeveloperMCPURL(t *testing.T) {
	for _, ok := range []string{"https://mcp.example.com/mcp", "http://10.0.0.5:8080/mcp?x=1", "http://localhost:3000"} {
		if err := ValidateDeveloperMCPURL(ok); err != nil {
			t.Fatalf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "mcp.example.com", "ftp://x/", "https://u:p@x/mcp", "https://x/mcp#a", "https://x/ mcp"} {
		if err := ValidateDeveloperMCPURL(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	remote := DeveloperMCPServer{Name: "far", Transport: "remote", URL: "https://mcp.example.com/mcp"}
	if err := remote.Validate(); err != nil {
		t.Fatal(err)
	}
	remote.Port = 3
	if remote.Validate() == nil {
		t.Fatal("port accepted on a remote server")
	}
}
