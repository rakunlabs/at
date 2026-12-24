package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
)

// Which attachments of a long Chats conversation still go to the model,
// modelled on OpenCode's boundMedia / MediaLimit: the newest are kept, older
// ones become a note. When the kept ones pass a trigger, the oldest are cut
// down to a lower target at once, so the cut (and with it the provider's
// prompt cache) stays put for the next messages instead of moving with each.
// Sizes are base64 lengths, as attachments travel.

type chatMediaBudget struct{ bytes, count int }

type chatMediaWindow struct {
	kinds           string // space separated; "" = every kind
	trigger, target chatMediaBudget
}

// The total stays below the server's 64 MiB request bound.
var chatMediaWindows = []chatMediaWindow{
	{"image", chatMediaBudget{bytes: 25 << 20}, chatMediaBudget{bytes: 15 << 20}},
	{"audio video", chatMediaBudget{count: 4}, chatMediaBudget{count: 2}},
	{"", chatMediaBudget{bytes: 48 << 20}, chatMediaBudget{bytes: 24 << 20}},
}

// chatMediaRetries is how often a rejected request is sent again with fewer
// attachments.
const chatMediaRetries = 4

type chatMediaItem struct {
	kind    string
	size    int
	dropped bool
}

func (w chatMediaWindow) matches(kind string) bool {
	return w.kinds == "" || strings.Contains(" "+w.kinds+" ", " "+kind+" ")
}

// apply marks what the window drops. The newest item is never dropped.
func (w chatMediaWindow) apply(items []*chatMediaItem) {
	var kept []*chatMediaItem
	for _, item := range items {
		if !item.dropped && w.matches(item.kind) {
			kept = append(kept, item)
		}
	}
	over := func(b chatMediaBudget, bytes, count int) bool {
		return (b.bytes > 0 && bytes > b.bytes) || (b.count > 0 && count > b.count)
	}
	cut, bytes := 0, 0
	for i, item := range kept {
		bytes += item.size
		if !over(w.trigger, bytes, i+1-cut) {
			continue
		}
		for cut < i && over(w.target, bytes, i+1-cut) {
			bytes -= kept[cut].size
			kept[cut].dropped = true
			cut++
		}
	}
}

func chatMediaRemoved(kind, name, mediaID string) string {
	label := kind
	if name != "" {
		label = fmt.Sprintf("%s %q", kind, name)
	}
	note := "[This " + label + " was removed to reduce the request size and is no longer visible to you. Do not make claims about its contents from memory; ask the user to attach it again if you need it."
	if mediaID != "" && kind == "image" {
		note += " generate_image can still use it as reference " + service.MediaRefScheme + mediaID + "."
	}
	return note + "]"
}

func storedMediaKind(part map[string]any) string {
	mime, _ := part["mime_type"].(string)
	switch kind, _ := part["type"].(string); {
	case kind == "image":
		return "image"
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	case strings.HasPrefix(mime, "video/"):
		return "video"
	}
	return "pdf"
}

// plan decides which saved attachments are left out, before any is loaded.
// rows are the whole context in order.
func (sr *storedMessageResolver) plan(rows []service.PlaygroundMessage) {
	var items []*chatMediaItem
	var keys []string
	for _, m := range rows {
		if m.Role == "assistant" {
			continue
		}
		parts, _ := m.Data["content"].([]any)
		for i, value := range parts {
			part, _ := value.(map[string]any)
			attachment, _ := part["attachment"].(bool)
			id, _ := part["media_id"].(string)
			if id == "" || (part["type"] != "image" && (part["type"] != "file" || !attachment)) {
				continue
			}
			size, _ := part["bytes"].(float64)
			items = append(items, &chatMediaItem{kind: storedMediaKind(part), size: int(size)})
			keys = append(keys, storedPartKey(m.ID, i))
		}
	}
	for _, w := range chatMediaWindows {
		w.apply(items)
	}
	sr.dropped = map[string]bool{}
	for i, item := range items {
		if item.dropped {
			sr.dropped[keys[i]] = true
		}
	}
}

func storedPartKey(id string, part int) string { return id + "#" + strconv.Itoa(part) }

// chatMediaLimit is what a provider's rejections taught about one
// conversation and model.
type chatMediaLimit struct {
	counts map[string]int
	bytes  int
}

func (l chatMediaLimit) windows() []chatMediaWindow {
	var out []chatMediaWindow
	for kind, n := range l.counts {
		out = append(out, chatMediaWindow{kind, chatMediaBudget{count: n}, chatMediaBudget{count: max(1, n*3/4)}})
	}
	if l.bytes > 0 {
		out = append(out, chatMediaWindow{"", chatMediaBudget{bytes: l.bytes}, chatMediaBudget{bytes: max(1, l.bytes/2)}})
	}
	return out
}

// chatMediaLimits remembers limits so that the next request does not have to
// be rejected first. Per replica and bounded; losing it costs one rejection.
type chatMediaLimits struct {
	mu     sync.Mutex
	limits map[string]chatMediaLimit
}

func (s *chatMediaLimits) get(key string) chatMediaLimit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limits[key]
}

func (s *chatMediaLimits) set(key string, limit chatMediaLimit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limits == nil || len(s.limits) >= 1000 {
		s.limits = map[string]chatMediaLimit{}
	}
	s.limits[key] = limit
}

type wireMediaPart struct {
	item          *chatMediaItem
	message, part int
	name          string
}

func wireMedia(messages []wire.OpenAIMessage) []wireMediaPart {
	kinds := map[string]string{"image_url": "image", "file": "pdf", "input_audio": "audio", "video_url": "video"}
	var out []wireMediaPart
	for i, m := range messages {
		var parts []json.RawMessage
		if len(m.Content) == 0 || m.Content[0] != '[' || json.Unmarshal(m.Content, &parts) != nil {
			continue
		}
		for j, raw := range parts {
			var part struct {
				Type string `json:"type"`
				File struct {
					Filename string `json:"filename"`
				} `json:"file"`
			}
			if json.Unmarshal(raw, &part) == nil && kinds[part.Type] != "" {
				out = append(out, wireMediaPart{&chatMediaItem{kind: kinds[part.Type], size: len(raw)}, i, j, part.File.Filename})
			}
		}
	}
	return out
}

// boundWireMedia applies a learned limit. The messages passed in are not
// modified; false means nothing had to go.
func boundWireMedia(messages []wire.OpenAIMessage, limit chatMediaLimit) ([]wire.OpenAIMessage, bool) {
	windows := limit.windows()
	if len(windows) == 0 {
		return messages, false
	}
	media := wireMedia(messages)
	items := make([]*chatMediaItem, len(media))
	for i, m := range media {
		items[i] = m.item
	}
	for _, w := range windows {
		w.apply(items)
	}
	out, changed := messages, false
	for _, m := range media {
		if !m.item.dropped {
			continue
		}
		if !changed {
			out, changed = append([]wire.OpenAIMessage(nil), messages...), true
		}
		var parts []json.RawMessage
		if json.Unmarshal(out[m.message].Content, &parts) != nil {
			continue
		}
		parts[m.part], _ = json.Marshal(map[string]string{"type": "text", "text": chatMediaRemoved(m.item.kind, m.name, "")})
		out[m.message].Content, _ = json.Marshal(parts)
	}
	return out, changed
}

var (
	chatMediaCountPattern = regexp.MustCompile(`(?i)too[ _]many[ _](images?|pdfs?|documents?|videos?|audios?|media)|too much media|(images?|pdfs?|documents?|videos?|audios?)[^.]{0,40}exceed|exceed[^.]{0,40}(number|count) of (images?|pdfs?|documents?|videos?|audios?)|at most \d+ (images?|pdfs?|documents?|videos?|audios?)|may include (one|\d+) (images?|pdfs?|documents?|videos?|audios?)`)
	// Limits on one attachment's own size or pages are not count limits.
	chatMediaEachPattern  = regexp.MustCompile(`(?i)\b(pixels?|dimensions?|megabytes?|bytes|\d+ ?(mb|mib|kb|px)|pages?)\b`)
	chatMediaMaxPattern   = regexp.MustCompile(`(?i)(?:max(?:imum)?(?: allowed)?(?: (?:number|count) of \w+)?(?: is| of)?\s*[:(]?\s*|at most |may include |> ?|limit(?: of| is)?\s*[:(]?\s*)(\d+)\b`)
	chatMediaKindPatterns = map[string]*regexp.Regexp{
		"image": regexp.MustCompile(`(?i)images?`), "pdf": regexp.MustCompile(`(?i)pdfs?|documents?`),
		"audio": regexp.MustCompile(`(?i)audios?`), "video": regexp.MustCompile(`(?i)videos?`),
	}
	chatPayloadPattern = regexp.MustCompile(`(?i)request_too_large|user_request_timeout|(request entity|payload|request body|request body is) too large|request exceeds the maximum (size|number of bytes)|exceeds the body size limit|request size exceeds|smaller request size`)
)

// recoverChatMedia turns a provider's rejection of the attachments (too many,
// or the request too large) into messages with fewer of them. false means the
// error is about something else or nothing is left to remove.
func (s *Server) recoverChatMedia(key string, messages []wire.OpenAIMessage, err error) ([]wire.OpenAIMessage, bool) {
	var upstream *service.UpstreamError
	text := err.Error()
	tooLarge := chatPayloadPattern.MatchString(text) || (errors.As(err, &upstream) && upstream.StatusCode == http.StatusRequestEntityTooLarge)
	tooMany := !tooLarge && chatMediaCountPattern.MatchString(text) && !chatMediaEachPattern.MatchString(text)
	if !tooLarge && !tooMany {
		return nil, false
	}
	counts, bytes := map[string]int{}, 0
	for _, m := range wireMedia(messages) {
		counts[m.item.kind]++
		bytes += m.item.size
	}
	previous := s.chatMedia.get(key)
	limit := chatMediaLimit{counts: map[string]int{}, bytes: previous.bytes}
	for kind, n := range previous.counts {
		limit.counts[kind] = n
	}
	if tooLarge {
		limit.bytes = bytes - 1
	} else {
		named := false
		for _, pattern := range chatMediaKindPatterns {
			named = named || pattern.MatchString(text)
		}
		for kind, sent := range counts {
			if named && !chatMediaKindPatterns[kind].MatchString(text) {
				continue
			}
			next := max(1, sent/2)
			if m := chatMediaMaxPattern.FindStringSubmatch(text); m != nil {
				if n, _ := strconv.Atoi(m[1]); n > 0 && n < sent {
					next = n
				}
			}
			limit.counts[kind] = next
		}
	}
	out, changed := boundWireMedia(messages, limit)
	if changed && key != "" {
		s.chatMedia.set(key, limit)
	}
	return out, changed
}
