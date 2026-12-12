package server

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
)

// Chats artifacts in background runs. Artifacts have no storage: every
// version is an artifact_create / artifact_update call or a reader's canvas
// edit in the transcript, and the page rebuilds them from it. This is a port
// of applyArtifactCall / collectArtifacts (helper/chat-artifacts.ts), so a
// run on the server reports to the model exactly what the browser loop would
// and the page shows the same artifacts afterwards. Keep the two in step.

const (
	chatArtifactCreate   = "artifact_create"
	chatArtifactUpdate   = "artifact_update"
	chatArtifactRead     = "artifact_read"
	chatArtifactMaxBytes = 512 * 1024
)

var (
	chatArtifactTypes    = []string{"html", "svg", "mermaid", "markdown", "code"}
	chatArtifactIDRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	chatArtifactEditRe   = regexp.MustCompile("(?s)<at-artifact-edit id=\"([a-z0-9-]{1,48})\">\n(.*?)\n</at-artifact-edit>\n?")
	chatArtifactSlugRe   = regexp.MustCompile(`[^a-z0-9]+`)
)

type chatArtifactVersion struct {
	Title, Type, Language, Content string
	ByUser                         bool
}

// chatArtifactState keeps artifacts in creation order, like the page's Map.
type chatArtifactState struct {
	order    []string
	versions map[string][]chatArtifactVersion
}

func newChatArtifactState() *chatArtifactState {
	return &chatArtifactState{versions: map[string][]chatArtifactVersion{}}
}

func (s *chatArtifactState) latest(id string) chatArtifactVersion {
	v := s.versions[id]
	return v[len(v)-1]
}

func (s *chatArtifactState) add(id string, v chatArtifactVersion) {
	if _, ok := s.versions[id]; !ok {
		s.order = append(s.order, id)
	}
	s.versions[id] = append(s.versions[id], v)
}

func chatArtifactSlug(title string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(title) {
		if r >= 0x300 && r <= 0x36f {
			continue
		}
		b.WriteRune(r)
	}
	slug := strings.ReplaceAll(strings.ToLower(b.String()), "ı", "i")
	slug = strings.Trim(chatArtifactSlugRe.ReplaceAllString(slug, "-"), "-")
	if len(slug) > 40 {
		slug = slug[:40]
	}
	slug = strings.TrimRight(slug, "-")
	if slug == "" {
		return "artifact"
	}
	return slug
}

func (s *chatArtifactState) uniqueID(base string) string {
	if _, taken := s.versions[base]; !taken {
		return base
	}
	if len(base) > 44 {
		base = base[:44]
	}
	for n := 2; ; n++ {
		id := fmt.Sprintf("%s-%d", base, n)
		if _, taken := s.versions[id]; !taken {
			return id
		}
	}
}

func chatArtifactJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// apply runs one artifact call and returns the result the model reads.
// Errors start with "Error:" and change nothing.
func (s *chatArtifactState) apply(name string, args map[string]any) string {
	fail := func(format string, a ...any) string { return "Error: " + fmt.Sprintf(format, a...) }
	switch name {
	case chatArtifactCreate:
		title, _ := args["title"].(string)
		title = strings.TrimSpace(title)
		if title == "" {
			return fail("title is required")
		}
		kind, _ := args["type"].(string)
		if !containsString(chatArtifactTypes, kind) {
			return fail("type must be one of %s", strings.Join(chatArtifactTypes, ", "))
		}
		content, _ := args["content"].(string)
		if content == "" {
			return fail("content is required")
		}
		if len(content) > chatArtifactMaxBytes {
			return fail("content is larger than %d KiB", chatArtifactMaxBytes/1024)
		}
		id, _ := args["id"].(string)
		if id != "" {
			if !chatArtifactIDRegexp.MatchString(id) {
				return fail("id must be lowercase letters, digits and dashes (max 48)")
			}
			if _, exists := s.versions[id]; exists {
				return fail("artifact %q already exists; use artifact_update to change it", id)
			}
		} else {
			id = s.uniqueID(chatArtifactSlug(title))
		}
		language := ""
		if kind == "code" {
			language, _ = args["language"].(string)
		}
		s.add(id, chatArtifactVersion{Title: title, Type: kind, Language: language, Content: content})
		return chatArtifactJSON(struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
			Title   string `json:"title"`
		}{id, 1, title})
	case chatArtifactUpdate:
		id, _ := args["id"].(string)
		if _, ok := s.versions[id]; !ok {
			existing := ""
			if len(s.order) > 0 {
				existing = "; existing: " + strings.Join(s.order, ", ")
			}
			return fail("no artifact %q%s", id, existing)
		}
		current := s.latest(id)
		replacement, hasContent := args["content"].(string)
		edits, hasEdits := args["edits"].([]any)
		if hasContent == hasEdits {
			return fail("pass either content (full replacement) or edits, not both")
		}
		content := current.Content
		if hasContent {
			content = replacement
		} else {
			if len(edits) == 0 {
				return fail("edits is empty")
			}
			for n, raw := range edits {
				edit, _ := raw.(map[string]any)
				oldText, okOld := edit["old_text"].(string)
				newText, okNew := edit["new_text"].(string)
				if !okOld || oldText == "" || !okNew {
					return fail("edit %d needs old_text and new_text", n+1)
				}
				at := strings.Index(content, oldText)
				if at < 0 {
					return fail("edit %d: old_text was not found; read the artifact and copy the text exactly", n+1)
				}
				if strings.Contains(content[at+1:], oldText) {
					return fail("edit %d: old_text occurs more than once; include more surrounding text", n+1)
				}
				content = content[:at] + newText + content[at+len(oldText):]
			}
		}
		if content == "" {
			return fail("content would be empty")
		}
		if len(content) > chatArtifactMaxBytes {
			return fail("content is larger than %d KiB", chatArtifactMaxBytes/1024)
		}
		next := current
		next.Content, next.ByUser = content, false
		if title, _ := args["title"].(string); strings.TrimSpace(title) != "" {
			next.Title = strings.TrimSpace(title)
		}
		s.add(id, next)
		return chatArtifactJSON(struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		}{id, len(s.versions[id])})
	case chatArtifactRead:
		id, _ := args["id"].(string)
		if id == "" {
			type entry struct {
				ID       string `json:"id"`
				Title    string `json:"title"`
				Type     string `json:"type"`
				Versions int    `json:"versions"`
			}
			list := make([]entry, 0, len(s.order))
			for _, id := range s.order {
				v := s.latest(id)
				list = append(list, entry{id, v.Title, v.Type, len(s.versions[id])})
			}
			return chatArtifactJSON(map[string]any{"artifacts": list})
		}
		versions, ok := s.versions[id]
		if !ok {
			return fail("no artifact %q", id)
		}
		index := len(versions)
		if number, ok := args["version"].(float64); ok {
			index = int(math.Floor(number))
		}
		if index < 1 || index > len(versions) {
			return fail("artifact %q has versions 1..%d", id, len(versions))
		}
		v := versions[index-1]
		return chatArtifactJSON(struct {
			ID           string `json:"id"`
			Version      int    `json:"version"`
			Latest       int    `json:"latest"`
			Title        string `json:"title"`
			Type         string `json:"type"`
			Language     string `json:"language,omitempty"`
			EditedByUser bool   `json:"edited_by_user,omitempty"`
			Content      string `json:"content"`
		}{id, index, len(versions), v.Title, v.Type, v.Language, v.ByUser, v.Content})
	}
	return fail("unknown artifact tool %q", name)
}

// applyUserEdits applies the reader's canvas edits carried by a user message.
func (s *chatArtifactState) applyUserEdits(text string) {
	if !strings.Contains(text, "<at-artifact-edit") {
		return
	}
	for _, match := range chatArtifactEditRe.FindAllStringSubmatch(text, -1) {
		id, content := match[1], strings.ReplaceAll(match[2], `<\/at-artifact-edit>`, "</at-artifact-edit>")
		if _, ok := s.versions[id]; !ok || content == "" {
			continue
		}
		v := s.latest(id)
		v.Content, v.ByUser = content, true
		s.add(id, v)
	}
}

// chatArtifactsFromHistory rebuilds the artifacts of a transcript. Calls
// without a result and failed calls changed nothing.
func chatArtifactsFromHistory(history []wire.OpenAIMessage) *chatArtifactState {
	results := map[string]string{}
	for _, m := range history {
		if m.Role == "tool" && m.ToolCallID != "" {
			results[m.ToolCallID] = extractChatRunText(m.Content)
		}
	}
	state := newChatArtifactState()
	for _, m := range history {
		if m.Role == "user" {
			state.applyUserEdits(extractChatRunText(m.Content))
			continue
		}
		if m.Role != "assistant" {
			continue
		}
		for _, call := range m.ToolCalls {
			name := call.Function.Name
			if name != chatArtifactCreate && name != chatArtifactUpdate {
				continue
			}
			result, ok := results[call.ID]
			if !ok || strings.HasPrefix(result, "Error") {
				continue
			}
			var args map[string]any
			if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil || args == nil {
				continue
			}
			// The result is authoritative for a generated id.
			if id, _ := args["id"].(string); name == chatArtifactCreate && id == "" {
				var created struct {
					ID string `json:"id"`
				}
				if json.Unmarshal([]byte(result), &created) == nil && created.ID != "" {
					args["id"] = created.ID
				}
			}
			state.apply(name, args)
		}
	}
	return state
}

// chatArtifactTools are the Chat tool definitions the page offers
// (Chat.svelte FRONTEND_TOOLS).
func chatArtifactTools() []service.Tool {
	return []service.Tool{
		{
			Name:        chatArtifactCreate,
			Description: "Create an artifact: a self-contained document shown to the user in a side panel with a live preview, where they can read, edit and download it. Use it for content the user will reuse or iterate on (a web page or small app, an SVG, a diagram, a long document, a complete code file), not for short snippets or explanations, which belong in your reply. Types: html (one complete HTML file with inline CSS/JS; it runs in a sandbox and may load scripts from public CDNs), svg, mermaid (diagram source without fences), markdown (a document), code (set language). Afterwards mention the artifact briefly in your reply instead of repeating its content.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":    map[string]any{"type": "string", "description": "Short title shown to the user"},
					"type":     map[string]any{"type": "string", "enum": chatArtifactTypes},
					"language": map[string]any{"type": "string", "description": "For type code: the language, e.g. python, typescript, go"},
					"content":  map[string]any{"type": "string", "description": "The complete content"},
					"id":       map[string]any{"type": "string", "description": "Optional id (lowercase letters, digits, dashes); generated from the title when omitted"},
				},
				"required": []string{"title", "type", "content"},
			},
		},
		{
			Name:        chatArtifactUpdate,
			Description: "Change an existing artifact, creating a new version. Prefer edits for small changes: each old_text must occur exactly once in the current content and is replaced by new_text, applied in order. Pass content instead to replace the whole artifact. The user may have edited the artifact in the canvas; their content then arrives in their message, or read it with artifact_read.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "The artifact id"},
					"edits": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":       "object",
							"properties": map[string]any{"old_text": map[string]any{"type": "string"}, "new_text": map[string]any{"type": "string"}},
							"required":   []string{"old_text", "new_text"},
						},
					},
					"content": map[string]any{"type": "string", "description": "Full replacement content"},
					"title":   map[string]any{"type": "string", "description": "New title (optional)"},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        chatArtifactRead,
			Description: "Read an artifact of this chat. Without id, lists the artifacts. Returns the latest version unless a version number is given.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"id": map[string]any{"type": "string"}, "version": map[string]any{"type": "number"}},
			},
		},
	}
}
