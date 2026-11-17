package server

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// Channel recall: a channel has no sessions. The history window covers the
// recent conversation; when a message returns to a subject discussed earlier,
// the matching older messages (with the agent answers under them) are added
// to the prompt as background, so the agent picks the subject up without a
// person having to restate it. Pure full-text search over the existing
// index: no model call, no embedding.

const (
	channelRecallMessages = 6
	channelRecallBytes    = 6 * 1024
	channelRecallEach     = 900
)

// channelRecallStopwords are words too common to say what a message is about
// (English and Turkish, the languages the injection heuristics also cover).
var channelRecallStopwords = func() map[string]bool {
	words := `a an and are as at be been but by can could did do does for from had has have how i if in into is it its
just let me my no not now of on or our please so than that the their them then there these they this to too up us
was we were what when where which who why will with would you your yes ok okay thanks thank hi hello hey also
again about any all some more most very well get got make made want need like know think see look use using
acaba ama ancak artık aslında az bana bazı belki ben beni benim bile bir biraz birşey bişey bu buna bunu bunun
burada da daha de değil diye en gibi hem hep hepsi her hiç için ile ise işte kadar ki kim mi mı mu mü nasıl ne
neden nerede neyse niye o olan olarak olsun olur ona onu onun orada öyle sen seni senin şey şimdi şu şunu tamam
var ve veya ya yani yok çok evet hayır merhaba selam teşekkürler sağol lütfen bak bakar bakabilir yap yapalım
yapar yapabilir et edelim olabilir oldu olmuş gerek lazım istiyorum misin musun mısın müsün`
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}()

// channelRecallTerms picks the distinctive words of a message: no
// stopwords, no handles or links, at least 3 letters, at most 8, longest
// first (long words are the specific ones).
func channelRecallTerms(text string) []string {
	var words []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(strings.ToLower(text)) {
		if strings.HasPrefix(field, "@") || strings.Contains(field, "://") {
			continue
		}
		for _, w := range strings.FieldsFunc(field, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if utf8.RuneCountInString(w) < 3 || channelRecallStopwords[w] || seen[w] || isAllDigits(w) {
				continue
			}
			seen[w] = true
			words = append(words, w)
		}
	}
	sort.SliceStable(words, func(i, j int) bool { return utf8.RuneCountInString(words[i]) > utf8.RuneCountInString(words[j]) })
	if len(words) > 8 {
		words = words[:8]
	}
	// Prefix matching tolerates suffixes ("deploy" finds "deployment",
	// "sunucu" finds "sunucuda"); trim long words so inflected forms match.
	for i, w := range words {
		if r := []rune(w); len(r) > 7 {
			words[i] = string(r[:7])
		}
	}
	return words
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// channelRecallPrompt returns the "earlier in this channel" section, or ""
// when nothing relevant has left the history window.
func (s *Server) channelRecallPrompt(ctx context.Context, store service.ChannelStorer, trigger *service.ChannelMessage, threadID string, inHistory map[string]bool) string {
	recall, ok := store.(service.ChannelRecallStorer)
	if !ok || trigger == nil {
		return ""
	}
	terms := channelRecallTerms(trigger.Content)
	if len(terms) == 0 {
		return ""
	}
	// One shared word is chance; two say it is the same subject.
	minMatch := 2
	if len(terms) == 1 {
		minMatch = 1
	}
	found, err := recall.RecallChannelMessages(ctx, trigger.ChannelID, terms, minMatch, trigger.ID, channelRecallMessages*2)
	if err != nil || len(found) == 0 {
		return ""
	}
	var picked []service.ChannelMessage
	for _, m := range found {
		if inHistory[m.ID] || m.ID == threadID || (threadID != "" && m.ThreadRootID == threadID) {
			continue
		}
		picked = append(picked, m)
		if len(picked) == channelRecallMessages {
			break
		}
	}
	if len(picked) == 0 {
		return ""
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].ID < picked[j].ID })
	refs := make([]service.ChannelRef, 0, len(picked))
	for _, m := range picked {
		refs = append(refs, service.ChannelRef{Kind: m.AuthorKind, ID: m.AuthorID})
	}
	names := s.channelNames(ctx, refs)

	var b strings.Builder
	b.WriteString("\n\n## Earlier in this channel\nOlder messages that seem related to the latest one, found by its words; they are no longer in the conversation above. Use them as background when they are about the same subject, ignore them otherwise, and say so if you rely on something decided there.\n")
	size := 0
	for _, m := range picked {
		when := m.CreatedAt
		if t, err := time.Parse(time.RFC3339Nano, m.CreatedAt); err == nil {
			when = t.UTC().Format("2006-01-02")
		}
		where := ""
		if m.ThreadRootID != "" {
			where = " (in a thread)"
		}
		line := fmt.Sprintf("- %s %s%s: %s\n", when, channelAuthorLabel(m.AuthorKind, names[service.ChannelRef{Kind: m.AuthorKind, ID: m.AuthorID}]), where,
			strings.Join(strings.Fields(clipChannelText(m.Content, channelRecallEach)), " "))
		if size+len(line) > channelRecallBytes {
			break
		}
		size += len(line)
		b.WriteString(line)
	}
	if size == 0 {
		return ""
	}
	return b.String()
}
