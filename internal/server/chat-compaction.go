package server

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/gateway/wire"
)

// How a conversation is compacted, following OpenCode (MIT; its
// session/compaction.ts, whose prompts are used here): a structured summary
// plus the newest messages kept as text, and an earlier summary is updated
// rather than summarized again. Mirrors _ui/src/lib/helper/chat-compaction.ts;
// both are tested against testdata/chat-compaction.json.

const (
	chatCompactKeep         = 15_000
	chatCompactReserveShare = 0.15
	chatCompactReserveMin   = 16_000
	chatCompactToolOutput   = 1_250
	chatCompactClip         = 2_000
	// chatUnknownWindow sizes a summary request when the window is unknown.
	chatUnknownWindow = 200_000

	chatCheckpointOpen   = "<conversation-checkpoint>"
	chatCheckpointClose  = "\n</conversation-checkpoint>"
	chatCheckpointLegacy = "[Summary of the earlier conversation"
)

//go:embed chat-compaction-prompts.json
var chatCompactionPromptsJSON []byte

var chatCompactionPrompts = func() (p struct{ New, Update, Shared, Nudge, Intro string }) {
	if err := json.Unmarshal(chatCompactionPromptsJSON, &p); err != nil {
		panic(err)
	}
	return p
}()

type compactionCall struct {
	Name string `json:"name"`
	Args string `json:"args"`
}

type compactionMessage struct {
	Role  string           `json:"role"`
	Text  string           `json:"text"`
	Calls []compactionCall `json:"calls"`
}

func compactionMessages(history []wire.OpenAIMessage) []compactionMessage {
	out := make([]compactionMessage, len(history))
	for i, m := range history {
		text := extractChatRunText(m.Content)
		for _, media := range wireMedia([]wire.OpenAIMessage{m}) {
			text = strings.TrimSpace(text + "\n[Attached " + strings.TrimSpace(media.item.kind+" "+media.name) + "]")
		}
		out[i] = compactionMessage{Role: m.Role, Text: text}
		for _, c := range m.ToolCalls {
			out[i].Calls = append(out[i].Calls, compactionCall{c.Function.Name, c.Function.Arguments})
		}
	}
	return out
}

func estimateTextTokens(text string) int {
	return int(math.Floor(float64(utf8.RuneCountInString(text))/4 + 0.5))
}

func chatCompactionCeiling(window int) int {
	reserve := int(float64(window) * chatCompactReserveShare)
	if window >= 2*chatCompactReserveMin {
		reserve = max(reserve, chatCompactReserveMin)
	}
	return window - reserve
}

func chatSummaryRoom(window int) int {
	return max(chatCompactionCeiling(window), window-chatCompactReserveMin)
}

func chatCompactionPrompt(update bool) string {
	if update {
		return chatCompactionPrompts.Update + "\n\n" + chatCompactionPrompts.Shared
	}
	return chatCompactionPrompts.New + "\n\n" + chatCompactionPrompts.Shared
}

func isStructuredSummary(text string) bool {
	headings := map[string]bool{}
	for line := range strings.SplitSeq(chatCompactionPrompts.Shared, "\n") {
		if strings.HasPrefix(line, "##") {
			headings[line] = true
		}
	}
	for line := range strings.SplitSeq(text, "\n") {
		if headings[strings.TrimSpace(line)] {
			return true
		}
	}
	return false
}

func chatCheckpoint(summary, recent string) string {
	out := chatCheckpointOpen + "\n" + chatCompactionPrompts.Intro + "\n\n<summary>\n" + strings.TrimSpace(summary) + "\n</summary>"
	if recent != "" {
		out += "\n\n<recent-context>\n" + recent + "\n</recent-context>"
	}
	return out + chatCheckpointClose
}

func isChatCheckpoint(text string) bool {
	return strings.HasPrefix(text, chatCheckpointOpen) || strings.HasPrefix(text, chatCheckpointLegacy)
}

// chatCheckpointParts splits a stored checkpoint; one from before this format
// is all summary.
func chatCheckpointParts(text string) (summary, recent string) {
	_, body, ok := strings.Cut(text, "\n<summary>\n")
	if !ok || !strings.HasPrefix(text, chatCheckpointOpen) {
		return text, ""
	}
	if summary, recent, ok := strings.Cut(body, "\n</summary>\n\n<recent-context>\n"); ok {
		return summary, strings.TrimSuffix(recent, "\n</recent-context>"+chatCheckpointClose)
	}
	return strings.TrimSuffix(body, "\n</summary>"+chatCheckpointClose), ""
}

func clipCompaction(value string) string {
	if len(value) <= chatCompactClip {
		return value
	}
	chars := []rune(value)
	if len(chars) <= chatCompactClip {
		return value
	}
	half := chatCompactClip / 2
	return fmt.Sprintf("%s\n[… %d characters omitted …]\n%s", string(chars[:half]), len(chars)-chatCompactClip, string(chars[len(chars)-half:]))
}

func (m compactionMessage) recentText() string {
	if m.Role != "tool" {
		return m.render(0)
	}
	text := m.Text
	if chars := []rune(text); len(chars) > chatCompactToolOutput {
		text = string(chars[:chatCompactToolOutput]) + "\n[truncated]"
	}
	return "[Tool result]: " + text
}

// How far an exchange is shortened: whole; tool results cut; tool results
// left out and arguments cut; only the user's text, cut; omitted.
const (
	compactOutputsClipped = iota + 1
	compactOutputsRemoved
	compactUserOnly
	compactOmitted
)

func (m compactionMessage) render(level int) string {
	if level == compactOmitted || (level >= compactUserOnly && m.Role != "user") {
		return ""
	}
	if m.Role == "tool" {
		switch {
		case level >= compactOutputsRemoved:
			return "[Tool result omitted]"
		case level >= compactOutputsClipped:
			return "[Tool result]: " + clipCompaction(m.Text)
		}
		return "[Tool result]: " + m.Text
	}
	var lines []string
	if m.Text != "" {
		label, text := "Assistant", m.Text
		if m.Role == "user" {
			label = "User"
		}
		if level >= compactUserOnly {
			text = clipCompaction(text)
		}
		lines = append(lines, "["+label+"]: "+text)
	}
	for _, c := range m.Calls {
		args := c.Args
		if level >= compactOutputsRemoved {
			args = clipCompaction(args)
		}
		lines = append(lines, "[Assistant tool call]: "+c.Name+"("+args+")")
	}
	return strings.Join(lines, "\n")
}

// compactionTail is the newest messages within keep tokens, as text, and the
// index of the first of them. A step's tool results stay with their calls.
func compactionTail(messages []compactionMessage, keep int) (start int, text string) {
	type unit struct {
		start int
		user  bool
		text  string
	}
	previous := len(messages) > 0 && isChatCheckpoint(messages[0].Text)
	var units []unit
	for i, m := range messages {
		if i == 0 && previous {
			continue
		}
		text := m.recentText()
		if text == "" {
			continue
		}
		if n := len(units); m.Role == "tool" && n > 0 && !units[n-1].user {
			units[n-1].text += "\n" + text
			continue
		}
		units = append(units, unit{i, m.Role == "user", text})
	}
	first := len(units)
	for total := 0; first > 0; first-- {
		total += estimateTextTokens(units[first-1].text) + 1
		if total > keep {
			break
		}
	}
	if first == 0 {
		// Everything fits: keep only the latest exchange beside the summary.
		// A single one is summarized whole, unless the checkpoint before it
		// already kept text; then only that checkpoint is.
		latest := len(units) - 1
		for latest >= 0 && !units[latest].user {
			latest--
		}
		if latest > 0 {
			first = latest
		} else {
			first = len(units)
			if previous {
				if _, recent := chatCheckpointParts(messages[0].Text); recent != "" {
					first = 0
				}
			}
		}
	}
	if first == len(units) {
		return len(messages), ""
	}
	texts := make([]string, 0, len(units)-first)
	for _, u := range units[first:] {
		texts = append(texts, u.text)
	}
	return units[first].start, strings.Join(texts, "\n\n")
}

// compactionTranscript is the conversation as text of about target tokens.
// Exchanges are shortened oldest first, one level at a time, so detail is
// lost from the oldest history first; the newest exchange is never omitted.
// An earlier summary always stays in front.
func compactionTranscript(messages []compactionMessage, target int) string {
	var out []string
	var exchanges [][5]string
	total := 0
	if len(messages) > 0 && isChatCheckpoint(messages[0].Text) {
		summary, recent := chatCheckpointParts(messages[0].Text)
		out = append(out, chatCheckpoint(summary, ""))
		total = estimateTextTokens(out[0])
		if recent != "" {
			exchanges = append(exchanges, [5]string{recent, recent, recent, recent, ""})
		}
		messages = messages[1:]
	}
	for i := 0; i < len(messages); {
		end := i + 1
		for end < len(messages) && messages[end].Role != "user" {
			end++
		}
		var levels [5]string
		for level := range levels {
			var lines []string
			for _, m := range messages[i:end] {
				if line := m.render(level); line != "" {
					lines = append(lines, line)
				}
			}
			levels[level] = strings.Join(lines, "\n")
		}
		exchanges = append(exchanges, levels)
		i = end
	}
	for _, e := range exchanges {
		total += estimateTextTokens(e[0])
	}
	levels := make([]int, len(exchanges))
	omitted := false
	for level := 1; level <= compactOmitted && total > target; level++ {
		for i := 0; i < len(exchanges) && total > target; i++ {
			if level == compactOmitted {
				if i == len(exchanges)-1 {
					continue
				}
				omitted = true
			}
			total += estimateTextTokens(exchanges[i][level]) - estimateTextTokens(exchanges[i][levels[i]])
			levels[i] = level
		}
	}
	if omitted {
		out = append(out, "[Earlier messages omitted]")
	}
	for i, e := range exchanges {
		if e[levels[i]] != "" {
			out = append(out, e[levels[i]])
		}
	}
	return strings.Join(out, "\n\n")
}
