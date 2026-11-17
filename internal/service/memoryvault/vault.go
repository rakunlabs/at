// Package memoryvault stores agent memory as an Obsidian-style vault of
// Markdown notes: YAML frontmatter, [[wikilinks]], #tags and daily notes.
// A vault is split into scopes (directories); every file operation goes
// through an os.Root opened at the scope, so a note name can never reach
// outside it, including through symlinks.
package memoryvault

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	// MaxNoteBytes bounds one note as stored (frontmatter included).
	MaxNoteBytes = 256 << 10
	// MaxNotes bounds the notes of one scope.
	MaxNotes = 10000
	// MaxNameBytes bounds a note name.
	MaxNameBytes = 200
	// DailyDir holds daily notes.
	DailyDir = "daily"
)

var (
	ErrNotFound = errors.New("note not found")
	ErrInvalid  = errors.New("invalid note")
	// ErrConflict: the note changed since it was read.
	ErrConflict = errors.New("the note changed since it was opened")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Scope is one directory of the vault. Name is how tools refer to it
// ("self", "shared"); Dir is its path relative to the vault base.
type Scope struct {
	Name string
	Dir  string
}

// Vault is the memory of one workspace.
type Vault struct {
	Base string
}

var writeLocks sync.Map // absolute scope dir -> *sync.Mutex

func lockFor(dir string) *sync.Mutex {
	m, _ := writeLocks.LoadOrStore(dir, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (v Vault) scopeDir(s Scope) (string, error) {
	if v.Base == "" || s.Dir == "" || filepath.IsAbs(s.Dir) || strings.Contains(s.Dir, "..") {
		return "", invalid("memory scope is not configured")
	}
	return filepath.Join(v.Base, filepath.FromSlash(s.Dir)), nil
}

func (v Vault) open(s Scope, create bool) (*os.Root, string, error) {
	dir, err := v.scopeDir(s)
	if err != nil {
		return nil, "", err
	}
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, "", fmt.Errorf("create memory scope: %w", err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, dir, nil
		}
		return nil, "", fmt.Errorf("open memory scope: %w", err)
	}
	return root, dir, nil
}

// NotePath turns a note name ("Projects/AT roadmap", optionally ending in
// .md) into its relative file path. Names use '/' between folders; segments
// may not be empty, start with '.', or contain characters Obsidian refuses
// in file names.
func NotePath(name string) (string, error) {
	name = strings.TrimSpace(name)
	if strings.HasSuffix(strings.ToLower(name), ".md") {
		name = name[:len(name)-3]
	}
	if name == "" {
		return "", invalid("note name is required")
	}
	if len(name) > MaxNameBytes || !utf8.ValidString(name) {
		return "", invalid("note name is too long (at most %d bytes)", MaxNameBytes)
	}
	if strings.ContainsAny(name, "\\#^[]|:*?\"<>") {
		return "", invalid("note names cannot contain \\ # ^ [ ] | : * ? \" < >")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", invalid("note names cannot contain control characters")
		}
	}
	if strings.HasPrefix(name, "/") {
		return "", invalid("note names are relative to the vault")
	}
	parts := strings.Split(name, "/")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, ".") {
			return "", invalid("invalid folder or note name %q", p)
		}
		parts[i] = p
	}
	return strings.Join(parts, "/") + ".md", nil
}

// NoteName is the name of a note path (without .md).
func NoteName(p string) string { return strings.TrimSuffix(p, ".md") }

// Note is one parsed note.
type Note struct {
	Scope       string         `json:"scope"`
	Name        string         `json:"note"`
	Title       string         `json:"title"`
	Frontmatter map[string]any `json:"frontmatter,omitempty"`
	Body        string         `json:"body,omitempty"`
	Tags        []string       `json:"tags"`
	Aliases     []string       `json:"aliases,omitempty"`
	Links       []string       `json:"links"`
	Created     string         `json:"created,omitempty"`
	Updated     string         `json:"updated,omitempty"`
}

// Split separates YAML frontmatter from the body. Content that does not
// start with a valid frontmatter block is all body.
func Split(content string) (map[string]any, string) {
	content = strings.TrimPrefix(content, "\ufeff")
	var rest string
	switch {
	case strings.HasPrefix(content, "---\n"):
		rest = content[4:]
	case strings.HasPrefix(content, "---\r\n"):
		rest = content[5:]
	default:
		return nil, content
	}
	end, after := -1, 0
	for i := 0; i <= len(rest); {
		j := strings.IndexByte(rest[i:], '\n')
		line := rest[i:]
		next := len(rest)
		if j >= 0 {
			line, next = rest[i:i+j], i+j+1
		}
		if strings.TrimRight(line, "\r ") == "---" {
			end, after = i, next
			break
		}
		if j < 0 {
			break
		}
		i = next
	}
	if end < 0 {
		return nil, content
	}
	fm := map[string]any{}
	if strings.TrimSpace(rest[:end]) != "" {
		if err := yaml.Unmarshal([]byte(rest[:end]), &fm); err != nil {
			return nil, content
		}
	}
	return fm, rest[after:]
}

var frontmatterOrder = []string{"title", "aliases", "tags", "created", "updated"}

// Render joins frontmatter and body. Known keys come first, the rest sorted.
func Render(fm map[string]any, body string) (string, error) {
	body = strings.TrimLeft(body, "\n")
	if len(fm) == 0 {
		return body, nil
	}
	keys := make([]string, 0, len(fm))
	for _, k := range frontmatterOrder {
		if _, ok := fm[k]; ok {
			keys = append(keys, k)
		}
	}
	var others []string
	for k := range fm {
		if !contains(frontmatterOrder, k) {
			others = append(others, k)
		}
	}
	sort.Strings(others)
	keys = append(keys, others...)
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, k := range keys {
		var val yaml.Node
		if err := val.Encode(fm[k]); err != nil {
			return "", fmt.Errorf("encode frontmatter %q: %w", k, err)
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &val)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return "", fmt.Errorf("encode frontmatter: %w", err)
	}
	_ = enc.Close()
	return "---\n" + buf.String() + "---\n" + body, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// stringList reads a frontmatter value written as a list or as one string
// (comma or space separated, the way people write tags by hand).
func stringList(v any) []string {
	var out []string
	switch t := v.(type) {
	case string:
		for _, f := range strings.FieldsFunc(t, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			out = append(out, f)
		}
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			} else if e != nil && !ok {
				out = append(out, fmt.Sprint(e))
			}
		}
	case []string:
		out = append(out, t...)
	}
	return out
}

func aliasList(v any) []string {
	if s, ok := v.(string); ok {
		if s = strings.TrimSpace(s); s != "" {
			return []string{s}
		}
		return nil
	}
	return stringList(v)
}

// NormalizeTag strips a leading '#' and surrounding space.
func NormalizeTag(t string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
}

func union(a []string, b ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		k := strings.ToLower(s)
		if s == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

var (
	linkRe      = regexp.MustCompile(`!?\[\[([^\[\]|#^\n]+)(?:[#^][^\[\]|\n]*)?(?:\|[^\[\]\n]*)?\]\]`)
	inlineTagRe = regexp.MustCompile(`(?:^|[\s(,])#([\p{L}_][\p{L}\p{N}_/-]*)`)
	headingRe   = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
)

// scanBody returns the wikilink targets and inline tags of a body, ignoring
// fenced and inline code.
func scanBody(body string) (links, tags []string) {
	inFence := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		line = stripInlineCode(line)
		for _, m := range linkRe.FindAllStringSubmatch(line, -1) {
			if t := strings.TrimSpace(m[1]); t != "" {
				links = append(links, t)
			}
		}
		for _, m := range inlineTagRe.FindAllStringSubmatch(line, -1) {
			tags = append(tags, strings.TrimRight(m[1], "/-"))
		}
	}
	return union(nil, links...), union(nil, tags...)
}

func stripInlineCode(line string) string {
	if !strings.Contains(line, "`") {
		return line
	}
	var b strings.Builder
	in := false
	for _, r := range line {
		if r == '`' {
			in = !in
			continue
		}
		if !in {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func parse(scope, rel, content string) Note {
	fm, body := Split(content)
	links, inline := scanBody(body)
	n := Note{Scope: scope, Name: NoteName(rel), Frontmatter: fm, Body: body, Links: links}
	n.Tags = union(nil, inline...)
	if fm != nil {
		var fmTags []string
		for _, t := range stringList(fm["tags"]) {
			fmTags = append(fmTags, NormalizeTag(t))
		}
		n.Tags = union(fmTags, n.Tags...)
		n.Aliases = aliasList(fm["aliases"])
		n.Created, _ = fm["created"].(string)
		n.Updated, _ = fm["updated"].(string)
		n.Title, _ = fm["title"].(string)
	}
	if n.Tags == nil {
		n.Tags = []string{}
	}
	if n.Links == nil {
		n.Links = []string{}
	}
	if n.Title == "" {
		if m := headingRe.FindStringSubmatch(body); m != nil {
			n.Title = m[1]
		} else {
			n.Title = path.Base(n.Name)
		}
	}
	return n
}

// Read returns one note.
func (v Vault) Read(s Scope, name string) (*Note, error) {
	rel, err := NotePath(name)
	if err != nil {
		return nil, err
	}
	root, _, err := v.open(s, false)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, ErrNotFound
	}
	defer root.Close()
	data, err := readBounded(root, rel)
	if err != nil {
		return nil, err
	}
	n := parse(s.Name, rel, string(data))
	if n.Updated == "" {
		if info, err := root.Stat(rel); err == nil {
			n.Updated = info.ModTime().UTC().Format(time.RFC3339)
		}
	}
	return &n, nil
}

func readBounded(root *os.Root, rel string) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read note: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read note: %w", err)
	}
	if info.IsDir() {
		return nil, ErrNotFound
	}
	if info.Size() > 4*MaxNoteBytes {
		return nil, invalid("note is larger than %d bytes", 4*MaxNoteBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, 4*MaxNoteBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read note: %w", err)
	}
	return data, nil
}

// Write modes.
const (
	ModeReplace = "replace"
	ModeAppend  = "append"
	ModePrepend = "prepend"
)

// WriteOptions control a write.
type WriteOptions struct {
	Mode    string
	Tags    []string
	Aliases []string
	Now     time.Time
	// lines joins appended text with a single newline (list entries).
	lines bool
}

// Write creates or updates a note. Frontmatter in content is merged over the
// stored frontmatter; tags and aliases accumulate; created is kept and
// updated is set to now. created reports whether the note is new.
func (v Vault) Write(s Scope, name, content string, opts WriteOptions) (*Note, bool, error) {
	rel, err := NotePath(name)
	if err != nil {
		return nil, false, err
	}
	mode := opts.Mode
	if mode == "" {
		mode = ModeReplace
	}
	if mode != ModeReplace && mode != ModeAppend && mode != ModePrepend {
		return nil, false, invalid("mode must be replace, append or prepend")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	stamp := now.UTC().Format(time.RFC3339)

	root, dir, err := v.open(s, true)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	mu := lockFor(dir)
	mu.Lock()
	defer mu.Unlock()

	var oldFM map[string]any
	var oldBody string
	existing, err := readBounded(root, rel)
	created := errors.Is(err, ErrNotFound)
	switch {
	case created:
		if count, err := countNotes(root); err != nil {
			return nil, false, err
		} else if count >= MaxNotes {
			return nil, false, invalid("this memory already holds %d notes; delete or merge some first", MaxNotes)
		}
	case err != nil:
		return nil, false, err
	default:
		oldFM, oldBody = Split(string(existing))
	}

	inFM, inBody := Split(content)
	fm := map[string]any{}
	for k, val := range oldFM {
		fm[k] = val
	}
	for k, val := range inFM {
		if k == "tags" || k == "aliases" || k == "created" {
			continue
		}
		fm[k] = val
	}
	body := inBody
	switch mode {
	case ModeAppend:
		if strings.TrimSpace(oldBody) != "" {
			sep := "\n\n"
			if opts.lines {
				sep = "\n"
			}
			body = strings.TrimRight(oldBody, "\n") + sep + strings.TrimLeft(inBody, "\n")
		}
	case ModePrepend:
		if strings.TrimSpace(oldBody) != "" {
			body = strings.TrimRight(inBody, "\n") + "\n\n" + strings.TrimLeft(oldBody, "\n")
		}
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}

	var tags []string
	for _, t := range append(append(stringList(oldFM["tags"]), stringList(inFM["tags"])...), opts.Tags...) {
		tags = append(tags, NormalizeTag(t))
	}
	if tags = union(nil, tags...); len(tags) > 0 {
		fm["tags"] = tags
	}
	if aliases := union(aliasList(oldFM["aliases"]), append(aliasList(inFM["aliases"]), opts.Aliases...)...); len(aliases) > 0 {
		fm["aliases"] = aliases
	}
	if c, ok := oldFM["created"].(string); ok && c != "" {
		fm["created"] = c
	} else {
		fm["created"] = stamp
	}
	fm["updated"] = stamp

	rendered, err := Render(fm, body)
	if err != nil {
		return nil, false, err
	}
	if len(rendered) > MaxNoteBytes {
		return nil, false, invalid("note would be %d bytes; the limit is %d. Split it into linked notes", len(rendered), MaxNoteBytes)
	}
	if err := writeAtomic(root, rel, []byte(rendered)); err != nil {
		return nil, false, err
	}
	n := parse(s.Name, rel, rendered)
	return &n, created, nil
}

func writeAtomic(root *os.Root, rel string, data []byte) error {
	if d := path.Dir(rel); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create folder: %w", err)
		}
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmp := path.Join(path.Dir(rel), ".tmp-"+hex.EncodeToString(rnd[:]))
	if err := root.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write note: %w", err)
	}
	if err := root.Rename(tmp, rel); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("write note: %w", err)
	}
	return nil
}

// Delete removes a note and any folders it leaves empty.
func (v Vault) Delete(s Scope, name string) error {
	rel, err := NotePath(name)
	if err != nil {
		return err
	}
	root, dir, err := v.open(s, false)
	if err != nil {
		return err
	}
	if root == nil {
		return ErrNotFound
	}
	defer root.Close()
	mu := lockFor(dir)
	mu.Lock()
	defer mu.Unlock()
	if err := root.Remove(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("delete note: %w", err)
	}
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if root.Remove(d) != nil {
			break
		}
	}
	return nil
}

// walk visits the notes of a scope (hidden files and folders skipped).
func walk(root *os.Root, fn func(rel string, info fs.FileInfo) error) error {
	count := 0
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." {
				return err
			}
			return nil
		}
		if p != "." && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.EqualFold(path.Ext(p), ".md") || !d.Type().IsRegular() {
			return nil
		}
		count++
		if count > MaxNotes {
			return fs.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		return fn(p, info)
	})
}

func countNotes(root *os.Root) (int, error) {
	n := 0
	err := walk(root, func(string, fs.FileInfo) error { n++; return nil })
	return n, err
}

// load reads every note of the given scopes.
func (v Vault) load(scopes []Scope) ([]Note, map[string]time.Time, error) {
	var notes []Note
	mtimes := map[string]time.Time{}
	for _, s := range scopes {
		root, _, err := v.open(s, false)
		if err != nil {
			return nil, nil, err
		}
		if root == nil {
			continue
		}
		err = walk(root, func(rel string, info fs.FileInfo) error {
			if info.Size() > 4*MaxNoteBytes {
				return nil
			}
			data, err := readBounded(root, rel)
			if err != nil {
				return nil
			}
			n := parse(s.Name, rel, string(data))
			if n.Updated == "" {
				n.Updated = info.ModTime().UTC().Format(time.RFC3339)
			}
			notes = append(notes, n)
			mtimes[s.Name+"\x00"+n.Name] = info.ModTime()
			return nil
		})
		root.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("read memory: %w", err)
		}
	}
	return notes, mtimes, nil
}

// ReadRaw returns a note's stored file content, for editing.
func (v Vault) ReadRaw(s Scope, name string) (string, error) {
	rel, err := NotePath(name)
	if err != nil {
		return "", err
	}
	root, _, err := v.open(s, false)
	if err != nil {
		return "", err
	}
	if root == nil {
		return "", ErrNotFound
	}
	defer root.Close()
	data, err := readBounded(root, rel)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// PutRaw stores content exactly as given (a person editing the file), so
// removing a tag or a frontmatter key in the editor really removes it.
// expected, when non-nil, must equal the stored content (nil-able: "" for a
// note that must not exist yet), so a save cannot silently overwrite a change
// an agent made meanwhile.
func (v Vault) PutRaw(s Scope, name, content string, expected *string) (*Note, error) {
	rel, err := NotePath(name)
	if err != nil {
		return nil, err
	}
	if len(content) > MaxNoteBytes {
		return nil, invalid("note is %d bytes; the limit is %d", len(content), MaxNoteBytes)
	}
	root, dir, err := v.open(s, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	mu := lockFor(dir)
	mu.Lock()
	defer mu.Unlock()
	current, err := readBounded(root, rel)
	missing := errors.Is(err, ErrNotFound)
	if err != nil && !missing {
		return nil, err
	}
	if expected != nil && (string(current) != *expected || (missing && *expected != "")) {
		return nil, ErrConflict
	}
	if missing {
		if count, err := countNotes(root); err != nil {
			return nil, err
		} else if count >= MaxNotes {
			return nil, invalid("this memory already holds %d notes", MaxNotes)
		}
	}
	if err := writeAtomic(root, rel, []byte(content)); err != nil {
		return nil, err
	}
	n := parse(s.Name, rel, content)
	return &n, nil
}
