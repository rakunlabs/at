package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// Tool names shared by several MCP servers. Two servers exposing the same
// tool (two dataport instances both serving dataport_query) must not leave
// the plain name with whichever source registered first: a caller would
// silently reach the wrong one. Every copy of a shared name is therefore
// exposed as <server prefix>__<tool> and routed only to its own server;
// names no other source serves keep their plain form. The Chats page mirrors
// this in _ui/src/lib/helper/mcp-tool-names.ts; testdata/mcp-tool-names.json
// holds the vectors both implementations are tested against.

const mcpToolNameMax = 64

// MCPToolPrefix turns a server label into a tool-name prefix:
// lower-case [a-z0-9_-], at most 32 characters.
func MCPToolPrefix(label string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(label) {
		// ASCII-only case folding keeps the TS mirror byte-identical.
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	prefix := strings.Trim(b.String(), "_")
	for strings.Contains(prefix, "__") {
		prefix = strings.ReplaceAll(prefix, "__", "_")
	}
	if len(prefix) > 32 {
		prefix = strings.TrimRight(prefix[:32], "_")
	}
	if prefix == "" {
		return "mcp"
	}
	return prefix
}

// MCPQualifiedToolName is prefix__tool, or a truncated form with a hash
// suffix when that is over 64 characters or the tool name needs cleaning.
func MCPQualifiedToolName(prefix, tool string) string {
	var b strings.Builder
	for _, r := range tool {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	clean := b.String()
	name := prefix + "__" + clean
	if len(name) <= mcpToolNameMax && clean == tool {
		return name
	}
	sum := sha256.Sum256([]byte(prefix + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:4])
	if len(name)+len(suffix) > mcpToolNameMax {
		name = name[:mcpToolNameMax-len(suffix)]
	}
	return name + suffix
}

// MCPNameGroup is one tool source for PlanMCPToolNames. Local groups (tools
// defined by the configuration itself) always keep plain names.
type MCPNameGroup struct {
	Key, Label string
	Local      bool
	Tools      []string
}

// MCPNamePlan maps group key → remote tool name → exposed name, plus each
// non-local group's prefix (for aliases) and the plain names no single
// source owns (with the names to call instead).
type MCPNamePlan struct {
	Names    map[string]map[string]string
	Prefixes map[string]string
	Shared   map[string][]string
}

// PlanMCPToolNames names every tool of groups, given in a fixed order (the
// configuration's), so the result does not depend on discovery order. A
// tool served by more than one group is qualified in every non-local group;
// a local copy keeps the plain name. Prefixes are unique per group, numbered
// in group order on a clash, and bumped further if a qualified name would
// take a plain one.
func PlanMCPToolNames(groups []MCPNameGroup) MCPNamePlan {
	owners := map[string]map[string]bool{}
	local := map[string]bool{}
	for _, g := range groups {
		for _, tool := range g.Tools {
			if g.Local {
				local[tool] = true
			}
			if owners[tool] == nil {
				owners[tool] = map[string]bool{}
			}
			owners[tool][g.Key] = true
		}
	}
	collides := func(tool string) bool { return len(owners[tool]) > 1 }

	plan := MCPNamePlan{Names: map[string]map[string]string{}, Prefixes: map[string]string{}, Shared: map[string][]string{}}
	plain := map[string]bool{}
	for _, g := range groups {
		for _, tool := range g.Tools {
			if g.Local || !collides(tool) {
				plain[tool] = true
			}
		}
	}
	usedPrefix := map[string]bool{}
	usedQualified := map[string]bool{}
	for _, g := range groups {
		if g.Local || plan.Prefixes[g.Key] != "" {
			continue
		}
		base := MCPToolPrefix(g.Label)
		prefix := base
		for n := 2; ; n++ {
			free := !usedPrefix[prefix]
			for _, tool := range g.Tools {
				if !free {
					break
				}
				if collides(tool) {
					q := MCPQualifiedToolName(prefix, tool)
					free = !plain[q] && !usedQualified[q]
				}
			}
			if free {
				break
			}
			prefix = fmt.Sprintf("%s%d", base, n)
		}
		usedPrefix[prefix] = true
		plan.Prefixes[g.Key] = prefix
		for _, tool := range g.Tools {
			if collides(tool) {
				usedQualified[MCPQualifiedToolName(prefix, tool)] = true
			}
		}
	}
	for _, g := range groups {
		names := plan.Names[g.Key]
		if names == nil {
			names = map[string]string{}
			plan.Names[g.Key] = names
		}
		for _, tool := range g.Tools {
			if g.Local || !collides(tool) {
				names[tool] = tool
				continue
			}
			q := MCPQualifiedToolName(plan.Prefixes[g.Key], tool)
			names[tool] = q
			if !local[tool] {
				plan.Shared[tool] = append(plan.Shared[tool], q)
			}
		}
	}
	return plan
}

// MCPServerLabel names a server that reports no name: the host of its URL,
// or the command for stdio.
func MCPServerLabel(label string) string {
	if u, err := url.Parse(label); err == nil && u.Host != "" {
		return u.Host
	}
	if fields := strings.Fields(label); len(fields) > 0 {
		return path.Base(fields[0])
	}
	return "mcp"
}
