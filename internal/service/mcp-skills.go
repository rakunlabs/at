package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// MCP Skills extension (io.modelcontextprotocol/skills, SEP-2640): servers
// publish Agent Skills as resources (conventionally skill://<path>/SKILL.md),
// enumerate them with skills/list and describe one with skills/get. Each entry
// carries the verbatim SKILL.md frontmatter and a complete manifest of the
// skill's files with SHA-256 digests and sizes, which a host verifies every
// read against.
const (
	MCPSkillsExtension = "io.modelcontextprotocol/skills"

	// Per-skill limits every conforming host must accept.
	MCPSkillMaxResources = 512
	MCPSkillMaxBytes     = 16 << 20

	mcpSkillDynamic = "dynamic"
)

// MCPSkillFile is one file of a skill manifest.
type MCPSkillFile struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

// MCPSkillEntry is one entry of skills/list or the skill of skills/get.
// Dynamic is set when the server publishes "resources": "dynamic" (content
// generated on demand, no digests); Files is the manifest otherwise.
type MCPSkillEntry struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Files       []MCPSkillFile `json:"-"`
	Dynamic     bool           `json:"-"`
}

type mcpSkillEntryWire struct {
	URI         string          `json:"uri"`
	Frontmatter map[string]any  `json:"frontmatter"`
	Resources   json.RawMessage `json:"resources"`
}

func (e MCPSkillEntry) MarshalJSON() ([]byte, error) {
	var resources any = e.Files
	if e.Dynamic {
		resources = mcpSkillDynamic
	} else if e.Files == nil {
		resources = []MCPSkillFile{}
	}
	return json.Marshal(struct {
		URI         string         `json:"uri"`
		Frontmatter map[string]any `json:"frontmatter"`
		Resources   any            `json:"resources"`
	}{e.URI, e.Frontmatter, resources})
}

func (e *MCPSkillEntry) UnmarshalJSON(data []byte) error {
	var wire mcpSkillEntryWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*e = MCPSkillEntry{URI: wire.URI, Frontmatter: wire.Frontmatter}
	raw := bytes.TrimSpace(wire.Resources)
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return fmt.Errorf("skill %q has no resources", wire.URI)
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || s != mcpSkillDynamic {
			return fmt.Errorf("skill %q: resources must be an array or %q", wire.URI, mcpSkillDynamic)
		}
		e.Dynamic = true
	default:
		if err := json.Unmarshal(raw, &e.Files); err != nil {
			return fmt.Errorf("skill %q: invalid resources: %w", wire.URI, err)
		}
	}
	return nil
}

// Name is the skill's frontmatter name.
func (e MCPSkillEntry) Name() string {
	s, _ := e.Frontmatter["name"].(string)
	return s
}

// Description is the skill's frontmatter description.
func (e MCPSkillEntry) Description() string {
	s, _ := e.Frontmatter["description"].(string)
	return s
}

// Root is the skill directory URI: the SKILL.md URI without "/SKILL.md".
func (e MCPSkillEntry) Root() string {
	return strings.TrimSuffix(e.URI, "/SKILL.md")
}

// File returns the manifest entry for uri.
func (e MCPSkillEntry) File(uri string) (MCPSkillFile, bool) {
	for _, f := range e.Files {
		if f.URI == uri {
			return f, true
		}
	}
	return MCPSkillFile{}, false
}

// TotalSize sums the manifest sizes.
func (e MCPSkillEntry) TotalSize() int64 {
	var total int64
	for _, f := range e.Files {
		total += f.Size
	}
	return total
}

// Validate checks the structural rules of an entry: the URI ends in
// /SKILL.md and its last path segment equals frontmatter.name, a manifest
// is complete (lists SKILL.md, only files inside the skill, no duplicates,
// well-formed digests) and within the per-skill limits.
func (e MCPSkillEntry) Validate() error {
	if !strings.HasSuffix(e.URI, "/SKILL.md") {
		return fmt.Errorf("skill URI %q must end in /SKILL.md", e.URI)
	}
	u, err := url.Parse(e.URI)
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("skill URI %q is not an absolute URI", e.URI)
	}
	name := e.Name()
	if name == "" || strings.TrimSpace(e.Description()) == "" {
		return fmt.Errorf("skill %q: frontmatter must carry name and description", e.URI)
	}
	root := e.Root()
	if last := root[strings.LastIndex(root, "/")+1:]; last != name {
		return fmt.Errorf("skill %q: last path segment %q does not match name %q", e.URI, last, name)
	}
	if e.Dynamic {
		return nil
	}
	if len(e.Files) == 0 {
		return fmt.Errorf("skill %q: resources manifest is empty", e.URI)
	}
	if len(e.Files) > MCPSkillMaxResources {
		return fmt.Errorf("skill %q has %d files, more than the %d a skill may have", e.URI, len(e.Files), MCPSkillMaxResources)
	}
	if total := e.TotalSize(); total > MCPSkillMaxBytes {
		return fmt.Errorf("skill %q is %d bytes, more than the %d MiB a skill may have", e.URI, total, MCPSkillMaxBytes>>20)
	}
	seen := map[string]bool{}
	for _, f := range e.Files {
		if seen[f.URI] {
			return fmt.Errorf("skill %q lists %q twice", e.URI, f.URI)
		}
		seen[f.URI] = true
		if f.URI != e.URI && !strings.HasPrefix(f.URI, root+"/") {
			return fmt.Errorf("skill %q lists %q, which is outside the skill", e.URI, f.URI)
		}
		if strings.Contains(strings.TrimPrefix(f.URI, root), "/../") || strings.HasSuffix(f.URI, "/..") {
			return fmt.Errorf("skill %q lists %q with a dot segment", e.URI, f.URI)
		}
		if !validSkillDigest(f.Digest) {
			return fmt.Errorf("skill %q: %q has malformed digest %q", e.URI, f.URI, f.Digest)
		}
		if f.Size < 0 {
			return fmt.Errorf("skill %q: %q has a negative size", e.URI, f.URI)
		}
	}
	if !seen[e.URI] {
		return fmt.Errorf("skill %q: manifest does not list SKILL.md", e.URI)
	}
	return nil
}

func validSkillDigest(d string) bool {
	hexPart, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hexPart) != 64 {
		return false
	}
	for _, c := range hexPart {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// MCPSkillDigest formats the SHA-256 digest of content the way manifests do.
func MCPSkillDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// VerifyMCPSkillFile checks bytes read for a manifest file: the length must
// equal size and the digest must match. Either failure means the content is
// not what the listing promised (tampered, or the skill changed since).
func VerifyMCPSkillFile(file MCPSkillFile, content []byte) error {
	if int64(len(content)) != file.Size {
		return fmt.Errorf("%s is %d bytes, the skill manifest says %d; the skill may have changed", file.URI, len(content), file.Size)
	}
	if got := MCPSkillDigest(content); got != file.Digest {
		return fmt.Errorf("%s does not match its digest in the skill manifest; the skill may have changed", file.URI)
	}
	return nil
}

// ParseSkillFrontmatter returns the YAML frontmatter of a SKILL.md as a
// JSON-shaped map and the body after it.
func ParseSkillFrontmatter(content []byte) (map[string]any, string, error) {
	text := strings.TrimPrefix(string(content), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, "", fmt.Errorf("SKILL.md does not start with YAML frontmatter")
	}
	rest := "\n" + text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, "", fmt.Errorf("SKILL.md frontmatter is not closed")
	}
	block := rest[:end]
	body := rest[end+4:]
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[i+1:] // the rest of the closing --- line
	} else {
		body = ""
	}
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(block), &fm); err != nil {
		return nil, "", fmt.Errorf("parse SKILL.md frontmatter: %w", err)
	}
	normalized, err := jsonShape(fm)
	if err != nil {
		return nil, "", err
	}
	m, _ := normalized.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, body, nil
}

// SameSkillFrontmatter compares a parsed frontmatter with the one an entry
// carries, field by field after normalizing both to JSON values. Two
// strings that are the same instant in time are equal: YAML timestamps
// (date: 2024-01-01) are rendered differently by every server's YAML
// library (2024-01-01, 2024-01-01T00:00:00Z, …T00:00:00.000Z).
func SameSkillFrontmatter(a, b map[string]any) bool {
	na, err1 := jsonShape(a)
	nb, err2 := jsonShape(b)
	return err1 == nil && err2 == nil && sameJSONValue(na, nb)
}

func sameJSONValue(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !sameJSONValue(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameJSONValue(x[i], y[i]) {
				return false
			}
		}
		return true
	case string:
		y, ok := b.(string)
		if !ok {
			return false
		}
		if x == y {
			return true
		}
		tx, ok1 := parseSkillTime(x)
		ty, ok2 := parseSkillTime(y)
		return ok1 && ok2 && tx.Equal(ty)
	}
	return reflect.DeepEqual(a, b)
}

func parseSkillTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func jsonShape(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("frontmatter is not JSON-representable: %w", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// MCPSkillFeatures is implemented by MCP clients that speak the Skills
// extension. Callers must check Capabilities().Skills first.
type MCPSkillFeatures interface {
	ListSkills(ctx context.Context) ([]MCPSkillEntry, error)
	GetSkill(ctx context.Context, uri string) (*MCPSkillEntry, error)
	ReadDirectory(ctx context.Context, uri string) ([]MCPResource, error)
}

func mcpListSkills(ctx context.Context, call mcpRequester) ([]MCPSkillEntry, error) {
	var out []MCPSkillEntry
	cursor := ""
	for page := 0; page < mcpMaxPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := call(ctx, "skills/list", params)
		if err != nil {
			return nil, err
		}
		var result struct {
			Skills     []json.RawMessage `json:"skills"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, fmt.Errorf("parse skills: %w", err)
		}
		for _, item := range result.Skills {
			// An invalid entry must not be loaded; skip it rather than
			// failing the whole listing.
			var entry MCPSkillEntry
			if json.Unmarshal(item, &entry) != nil || entry.Validate() != nil {
				continue
			}
			out = append(out, entry)
		}
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	return out, nil
}

func mcpGetSkill(ctx context.Context, call mcpRequester, uri string) (*MCPSkillEntry, error) {
	raw, err := call(ctx, "skills/get", map[string]any{"uri": uri})
	if err != nil {
		return nil, err
	}
	var result struct {
		Skill MCPSkillEntry `json:"skill"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("parse skill: %w", err)
	}
	if result.Skill.URI != uri {
		return nil, fmt.Errorf("skills/get returned %q for %q", result.Skill.URI, uri)
	}
	if err := result.Skill.Validate(); err != nil {
		return nil, err
	}
	return &result.Skill, nil
}

func mcpReadDirectory(ctx context.Context, call mcpRequester, uri string) ([]MCPResource, error) {
	var out []MCPResource
	cursor := ""
	for page := 0; page < mcpMaxPages; page++ {
		params := map[string]any{"uri": uri}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := call(ctx, "resources/directory/read", params)
		if err != nil {
			return nil, err
		}
		var result struct {
			Resources  []MCPResource `json:"resources"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, fmt.Errorf("parse directory: %w", err)
		}
		out = append(out, result.Resources...)
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	return out, nil
}

// skillsExtensionSettings parses the extension's capability object; ok is
// false when the server does not declare the extension.
func skillsExtensionSettings(extensions map[string]json.RawMessage) (declared, directoryRead bool) {
	raw, ok := extensions[MCPSkillsExtension]
	if !ok {
		return false, false
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" {
		return false, false
	}
	var settings struct {
		DirectoryRead bool `json:"directoryRead"`
	}
	_ = json.Unmarshal(raw, &settings)
	return true, settings.DirectoryRead
}

func (c *HTTPMCPClient) ListSkills(ctx context.Context) ([]MCPSkillEntry, error) {
	return mcpListSkills(ctx, c.request)
}
func (c *HTTPMCPClient) GetSkill(ctx context.Context, uri string) (*MCPSkillEntry, error) {
	return mcpGetSkill(ctx, c.request, uri)
}
func (c *HTTPMCPClient) ReadDirectory(ctx context.Context, uri string) ([]MCPResource, error) {
	return mcpReadDirectory(ctx, c.request, uri)
}

func (c *StdioMCPClient) ListSkills(ctx context.Context) ([]MCPSkillEntry, error) {
	return mcpListSkills(ctx, c.request)
}
func (c *StdioMCPClient) GetSkill(ctx context.Context, uri string) (*MCPSkillEntry, error) {
	return mcpGetSkill(ctx, c.request, uri)
}
func (c *StdioMCPClient) ReadDirectory(ctx context.Context, uri string) ([]MCPResource, error) {
	return mcpReadDirectory(ctx, c.request, uri)
}

func (c *executionMCPClient) skills(ctx context.Context) (MCPSkillFeatures, error) {
	if err := CheckExecution(ctx, ExecutionAction{Kind: "resource", Name: "mcp.use", ResourceID: c.resourceID}); err != nil {
		return nil, err
	}
	f, ok := c.client.(MCPSkillFeatures)
	if !ok {
		return nil, ErrUnsupportedOperation
	}
	return f, nil
}

func (c *executionMCPClient) ListSkills(ctx context.Context) ([]MCPSkillEntry, error) {
	f, err := c.skills(ctx)
	if err != nil {
		return nil, err
	}
	return f.ListSkills(ctx)
}

func (c *executionMCPClient) GetSkill(ctx context.Context, uri string) (*MCPSkillEntry, error) {
	f, err := c.skills(ctx)
	if err != nil {
		return nil, err
	}
	return f.GetSkill(ctx, uri)
}

func (c *executionMCPClient) ReadDirectory(ctx context.Context, uri string) ([]MCPResource, error) {
	f, err := c.skills(ctx)
	if err != nil {
		return nil, err
	}
	return f.ReadDirectory(ctx, uri)
}

// MCPResourceBytes returns the raw bytes of one resources/read item: the
// UTF-8 text, or the decoded blob.
func MCPResourceBytes(c MCPResourceContents) ([]byte, error) {
	if c.Blob != "" {
		data, err := base64.StdEncoding.DecodeString(c.Blob)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", c.URI, err)
		}
		return data, nil
	}
	return []byte(c.Text), nil
}
