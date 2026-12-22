package service

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The vectors are shared with _ui/tests/mcp-tool-names.test.mjs: the Chats
// page names MCP-set tools in TS and a code_execute script reaches them in
// Go, so both must agree byte for byte.
type mcpToolNameVectors struct {
	Prefixes []struct {
		Label, Want string
	} `json:"prefixes"`
	Qualified []struct {
		Prefix, Tool, Want string
	} `json:"qualified"`
	Plans []struct {
		Name   string         `json:"name"`
		Groups []MCPNameGroup `json:"groups"`
		Want   MCPNamePlan    `json:"want"`
	} `json:"plans"`
}

func TestMCPToolNameVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/mcp-tool-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var v mcpToolNameVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Prefixes {
		if got := MCPToolPrefix(c.Label); got != c.Want {
			t.Errorf("MCPToolPrefix(%q) = %q, want %q", c.Label, got, c.Want)
		}
	}
	for _, c := range v.Qualified {
		if got := MCPQualifiedToolName(c.Prefix, c.Tool); got != c.Want {
			t.Errorf("MCPQualifiedToolName(%q, %q) = %q, want %q", c.Prefix, c.Tool, got, c.Want)
		}
	}
	for _, c := range v.Plans {
		got := PlanMCPToolNames(c.Groups)
		if len(got.Shared) == 0 {
			got.Shared = nil
		}
		want := c.Want
		if len(want.Shared) == 0 {
			want.Shared = nil
		}
		if !reflect.DeepEqual(got.Names, want.Names) || !reflect.DeepEqual(got.Prefixes, want.Prefixes) || !reflect.DeepEqual(got.Shared, want.Shared) {
			gotJSON, _ := json.Marshal(got)
			t.Errorf("%s: plan = %s", c.Name, gotJSON)
		}
	}
}
