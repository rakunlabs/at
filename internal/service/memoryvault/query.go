package memoryvault

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Summary is a note in a listing or search result.
type Summary struct {
	Scope   string   `json:"scope"`
	Name    string   `json:"note"`
	Title   string   `json:"title"`
	Tags    []string `json:"tags"`
	Updated string   `json:"updated,omitempty"`
	Snippet string   `json:"snippet,omitempty"`
	Score   int      `json:"score,omitempty"`
}

func summarize(n Note) Summary {
	return Summary{Scope: n.Scope, Name: n.Name, Title: n.Title, Tags: n.Tags, Updated: n.Updated}
}

// ListOptions select notes for List.
type ListOptions struct {
	Folder string
	Tag    string
	Limit  int
}

// List returns notes, most recently updated first.
func (v Vault) List(scopes []Scope, opts ListOptions) ([]Summary, int, error) {
	notes, mtimes, err := v.load(scopes)
	if err != nil {
		return nil, 0, err
	}
	folder := strings.Trim(strings.TrimSpace(opts.Folder), "/")
	tag := strings.ToLower(NormalizeTag(opts.Tag))
	var out []Note
	for _, n := range notes {
		if folder != "" && !strings.HasPrefix(strings.ToLower(n.Name), strings.ToLower(folder)+"/") {
			continue
		}
		if tag != "" && !hasTag(n.Tags, tag) {
			continue
		}
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return mtimes[out[i].Scope+"\x00"+out[i].Name].After(mtimes[out[j].Scope+"\x00"+out[j].Name])
	})
	total := len(out)
	limit := clampLimit(opts.Limit, 50, 200)
	if len(out) > limit {
		out = out[:limit]
	}
	res := make([]Summary, 0, len(out))
	for _, n := range out {
		res = append(res, summarize(n))
	}
	return res, total, nil
}

func clampLimit(n, def, max int) int {
	if n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

// hasTag matches a tag or any of its nested children (#project matches
// #project/at, as in Obsidian).
func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		t = strings.ToLower(t)
		if t == want || strings.HasPrefix(t, want+"/") {
			return true
		}
	}
	return false
}

// SearchOptions refine Search.
type SearchOptions struct {
	Tags   []string
	Folder string
	Limit  int
}

// Search finds notes containing every query term (case-insensitive) in the
// title, name, aliases, tags or body. #tag terms in the query are tag
// filters. Matches in titles and names rank above matches in the text.
func (v Vault) Search(scopes []Scope, query string, opts SearchOptions) ([]Summary, error) {
	var terms []string
	tags := append([]string{}, opts.Tags...)
	for _, f := range strings.Fields(query) {
		if strings.HasPrefix(f, "#") && len(f) > 1 {
			tags = append(tags, f)
			continue
		}
		terms = append(terms, strings.ToLower(f))
	}
	if len(terms) == 0 && len(tags) == 0 {
		return nil, invalid("query is required")
	}
	if len(terms) > 16 {
		terms = terms[:16]
	}
	notes, _, err := v.load(scopes)
	if err != nil {
		return nil, err
	}
	folder := strings.ToLower(strings.Trim(strings.TrimSpace(opts.Folder), "/"))
	var hits []Summary
	for _, n := range notes {
		if folder != "" && !strings.HasPrefix(strings.ToLower(n.Name), folder+"/") {
			continue
		}
		ok := true
		for _, t := range tags {
			if !hasTag(n.Tags, strings.ToLower(NormalizeTag(t))) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		title := strings.ToLower(n.Title + " " + path.Base(n.Name) + " " + strings.Join(n.Aliases, " "))
		tagText := strings.ToLower(strings.Join(n.Tags, " "))
		body := strings.ToLower(n.Body)
		score := 0
		for _, t := range terms {
			s := 0
			if strings.Contains(title, t) {
				s += 10
			}
			if strings.Contains(strings.ToLower(n.Name), t) {
				s += 4
			}
			if strings.Contains(tagText, t) {
				s += 5
			}
			if c := strings.Count(body, t); c > 0 {
				s += min(c, 10)
			}
			if s == 0 {
				ok = false
				break
			}
			score += s
		}
		if !ok {
			continue
		}
		if len(terms) == 0 {
			score = 1
		}
		h := summarize(n)
		h.Score = score
		h.Snippet = snippet(n.Body, terms)
		hits = append(hits, h)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Updated > hits[j].Updated
	})
	if limit := clampLimit(opts.Limit, 20, 100); len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// snippet returns about 240 characters of body around the first match.
func snippet(body string, terms []string) string {
	text := strings.Join(strings.Fields(body), " ")
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	at := 0
	for _, t := range terms {
		if i := strings.Index(lower, t); i >= 0 {
			at = i
			break
		}
	}
	runes := []rune(text)
	pos := len([]rune(text[:at]))
	start := max(0, pos-80)
	end := min(len(runes), start+240)
	out := string(runes[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(runes) {
		out += "…"
	}
	return out
}

// Ref names a note in another note's link list.
type Ref struct {
	Scope  string `json:"scope,omitempty"`
	Note   string `json:"note,omitempty"`
	Target string `json:"target"`
}

// Links describes a note's place in the link graph.
type Links struct {
	Scope      string    `json:"scope"`
	Note       string    `json:"note"`
	Outgoing   []Ref     `json:"outgoing"`
	Unresolved []string  `json:"unresolved"`
	Backlinks  []Summary `json:"backlinks"`
}

type index struct {
	notes   []Note
	byScope map[string][]int
}

func newIndex(notes []Note) *index {
	ix := &index{notes: notes, byScope: map[string][]int{}}
	for i, n := range notes {
		ix.byScope[n.Scope] = append(ix.byScope[n.Scope], i)
	}
	return ix
}

func normName(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".md"))
}

func matches(n Note, target string) bool {
	t := normName(target)
	name := strings.ToLower(n.Name)
	if t == name || (!strings.Contains(t, "/") && t == strings.ToLower(path.Base(n.Name))) {
		return true
	}
	if strings.Contains(t, "/") && strings.HasSuffix(name, "/"+t) {
		return true
	}
	for _, a := range n.Aliases {
		if strings.ToLower(strings.TrimSpace(a)) == t {
			return true
		}
	}
	return false
}

// resolve finds the note a link points at, preferring the linking note's
// own scope and then the shortest path (Obsidian's rule for ambiguous names).
// A target may name a scope explicitly ("shared/Note").
func (ix *index) resolve(from, target string, scopeNames []string) (int, bool) {
	order := []string{from}
	for _, s := range scopeNames {
		if s != from {
			order = append(order, s)
		}
	}
	if i := strings.IndexByte(target, '/'); i > 0 {
		for _, s := range scopeNames {
			if strings.EqualFold(target[:i], s) {
				if j, ok := ix.find(s, target[i+1:]); ok {
					return j, true
				}
			}
		}
	}
	for _, s := range order {
		if j, ok := ix.find(s, target); ok {
			return j, true
		}
	}
	return -1, false
}

func (ix *index) find(scope, target string) (int, bool) {
	best := -1
	for _, i := range ix.byScope[scope] {
		if matches(ix.notes[i], target) && (best < 0 || len(ix.notes[i].Name) < len(ix.notes[best].Name)) {
			best = i
		}
	}
	return best, best >= 0
}

func scopeNames(scopes []Scope) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, s.Name)
	}
	return out
}

// LinksOf returns a note's outgoing links (resolved or not) and the notes
// linking to it, across the given scopes.
func (v Vault) LinksOf(scopes []Scope, scope, name string) (*Links, error) {
	rel, err := NotePath(name)
	if err != nil {
		return nil, err
	}
	notes, _, err := v.load(scopes)
	if err != nil {
		return nil, err
	}
	ix := newIndex(notes)
	self := -1
	for _, i := range ix.byScope[scope] {
		if strings.EqualFold(notes[i].Name, NoteName(rel)) {
			self = i
		}
	}
	if self < 0 {
		return nil, ErrNotFound
	}
	names := scopeNames(scopes)
	out := &Links{Scope: scope, Note: notes[self].Name, Outgoing: []Ref{}, Unresolved: []string{}, Backlinks: []Summary{}}
	for _, l := range notes[self].Links {
		if j, ok := ix.resolve(scope, l, names); ok {
			out.Outgoing = append(out.Outgoing, Ref{Scope: notes[j].Scope, Note: notes[j].Name, Target: l})
		} else {
			out.Unresolved = append(out.Unresolved, l)
		}
	}
	for i, n := range notes {
		if i == self {
			continue
		}
		for _, l := range n.Links {
			if j, ok := ix.resolve(n.Scope, l, names); ok && j == self {
				out.Backlinks = append(out.Backlinks, summarize(n))
				break
			}
		}
	}
	return out, nil
}

// BrokenLink is a link to a note that does not exist.
type BrokenLink struct {
	Scope  string `json:"scope"`
	Note   string `json:"note"`
	Target string `json:"target"`
}

// Graph summarises the link graph: broken links and notes nothing links to.
type Graph struct {
	Notes   int          `json:"notes"`
	Links   int          `json:"links"`
	Broken  []BrokenLink `json:"broken_links"`
	Orphans []Summary    `json:"orphans"`
}

// Graph reports broken links and orphans (at most 100 of each).
func (v Vault) Graph(scopes []Scope) (*Graph, error) {
	notes, _, err := v.load(scopes)
	if err != nil {
		return nil, err
	}
	ix := newIndex(notes)
	names := scopeNames(scopes)
	linked := make([]bool, len(notes))
	g := &Graph{Notes: len(notes), Broken: []BrokenLink{}, Orphans: []Summary{}}
	for _, n := range notes {
		for _, l := range n.Links {
			g.Links++
			if j, ok := ix.resolve(n.Scope, l, names); ok {
				linked[j] = true
			} else if len(g.Broken) < 100 {
				g.Broken = append(g.Broken, BrokenLink{Scope: n.Scope, Note: n.Name, Target: l})
			}
		}
	}
	for i, n := range notes {
		if !linked[i] && len(n.Links) == 0 && !strings.HasPrefix(n.Name, DailyDir+"/") && len(g.Orphans) < 100 {
			g.Orphans = append(g.Orphans, summarize(n))
		}
	}
	return g, nil
}

// DailyName is the note name of a day's note.
func DailyName(day time.Time) string { return DailyDir + "/" + day.Format("2006-01-02") }

// ParseDay reads YYYY-MM-DD, "today" or "yesterday" in loc.
func ParseDay(s string, now time.Time, loc *time.Location) (time.Time, error) {
	now = now.In(loc)
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "today":
		return now, nil
	case "yesterday":
		return now.AddDate(0, 0, -1), nil
	}
	d, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(s), loc)
	if err != nil {
		return time.Time{}, invalid("date must be YYYY-MM-DD, today or yesterday")
	}
	return d, nil
}

// AppendDaily adds a timestamped bullet to the day's note, creating it with
// a heading and a daily tag.
func (v Vault) AppendDaily(s Scope, entry string, now time.Time, loc *time.Location) (*Note, error) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return nil, invalid("entry is required")
	}
	local := now.In(loc)
	lines := strings.Split(entry, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = "  " + strings.TrimRightFunc(lines[i], unicode.IsSpace)
	}
	bullet := fmt.Sprintf("- %s %s", local.Format("15:04"), strings.Join(lines, "\n"))
	name := DailyName(local)
	if _, err := v.Read(s, name); err == ErrNotFound {
		bullet = "# " + local.Format("2006-01-02 Monday") + "\n\n" + bullet
	}
	n, _, err := v.Write(s, name, bullet, WriteOptions{Mode: ModeAppend, Tags: []string{"daily"}, Now: now, lines: true})
	return n, err
}

// Resolve finds the note a [[target]] written in scope from points at.
func (v Vault) Resolve(scopes []Scope, from, target string) (Ref, bool, error) {
	target = strings.TrimSpace(target)
	if i := strings.IndexAny(target, "#^|"); i >= 0 {
		target = strings.TrimSpace(target[:i])
	}
	if target == "" {
		return Ref{}, false, nil
	}
	notes, _, err := v.load(scopes)
	if err != nil {
		return Ref{}, false, err
	}
	ix := newIndex(notes)
	j, ok := ix.resolve(from, target, scopeNames(scopes))
	if !ok {
		return Ref{Target: target}, false, nil
	}
	return Ref{Scope: notes[j].Scope, Note: notes[j].Name, Target: target}, true, nil
}
