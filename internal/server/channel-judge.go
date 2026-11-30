package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// The channel judge answers "who is this message for?" with a System 1
// decision provider (Laya, TypeSafe Jev): one noul (probability the
// statement holds) per question. It only scores; code picks the candidates
// beforehand and applies the thresholds afterwards, and every caller has a
// rule-based answer for when no judge is configured or it fails.
const (
	channelJudgeTimeout = 3 * time.Second
	// channelAddresseeThreshold: a mentioned agent at or above this is asked
	// to act now; below it is only referenced.
	channelAddresseeThreshold = 0.5
	// channelRouterThreshold: an unmentioned message goes to an agent only
	// at or above this, and only when it needs an agent at all.
	channelRouterThreshold = 0.5
	// channelJudgeStateChars bounds the text one decision reads.
	channelJudgeStateChars = 4000
)

// channelJudge is the decision seam; tests replace it.
type channelJudge interface {
	// Noul returns, per question ID, the probability that the statement is
	// true of state.
	Noul(ctx context.Context, state string, questions map[string]string) (map[string]float64, error)
}

type providerChannelJudge struct {
	provider service.DecisionProvider
	model    string
	// ctx carries the poster's bound execution identity; calls keep its
	// values and follow the caller's cancellation.
	ctx context.Context
	// fallback answers with the provider's chat model when it cannot take
	// decisions (an OpenAI provider signed in with ChatGPT, say).
	fallback *chatChannelJudge
}

// boundJudgeContext keeps the poster's identity from base while following
// the caller's cancellation.
func boundJudgeContext(ctx, base context.Context) (context.Context, func()) {
	if base == nil {
		return ctx, func() {}
	}
	bound, stop := context.WithCancel(context.WithoutCancel(base))
	release := context.AfterFunc(ctx, stop)
	return bound, func() { release(); stop() }
}

func (j providerChannelJudge) Noul(ctx context.Context, state string, questions map[string]string) (map[string]float64, error) {
	out, err := j.decide(ctx, state, questions)
	if err != nil && j.fallback != nil && ctx.Err() == nil && decisionUnavailable(err) {
		return j.fallback.Noul(ctx, state, questions)
	}
	return out, err
}

// decisionUnavailable: the provider cannot take decisions at all (ChatGPT
// sign-in, a chat-only type) or refused the request as such (a chat model
// sent to a decisions endpoint). Outages and rate limits are not retried
// through chat, which would double the wait.
func decisionUnavailable(err error) bool {
	if errors.Is(err, service.ErrUnsupportedOperation) {
		return true
	}
	var upstream *service.UpstreamError
	if errors.As(err, &upstream) {
		switch upstream.StatusCode {
		case 400, 404, 405, 422, 501:
			return true
		}
	}
	return false
}

func (j providerChannelJudge) decide(ctx context.Context, state string, questions map[string]string) (map[string]float64, error) {
	ctx, release := boundJudgeContext(ctx, j.ctx)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, channelJudgeTimeout)
	defer cancel()
	qs := make(map[string]any, len(questions))
	for id, text := range questions {
		qs[id] = map[string]any{"type": "noul", "instructions": text}
	}
	resp, err := j.provider.Decide(ctx, service.DecisionRequest{Model: j.model, State: state, Questions: qs})
	if err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(questions))
	for id := range questions {
		p, ok := noulProbability(resp.Answers[id])
		if !ok {
			return nil, fmt.Errorf("judge gave no probability for %q", id)
		}
		out[id] = p
	}
	return out, nil
}

// noulProbability reads a noul answer: {"noul": p} on TypeSafe Jev and
// laya-serve, with a few tolerated spellings for compatible services.
func noulProbability(answer any) (float64, bool) {
	m, ok := answer.(map[string]any)
	if !ok {
		if f, ok := answer.(float64); ok {
			return f, f >= 0 && f <= 1
		}
		return 0, false
	}
	for _, key := range []string{"noul", "probability", "p", "answer_confidence"} {
		if f, ok := m[key].(float64); ok && f >= 0 && f <= 1 {
			return f, true
		}
	}
	return 0, false
}

// channelJudgeFor resolves the workspace's configured judge under the run's
// identity, so provider admission and budgets apply. nil means no judge.
func (s *Server) channelJudgeFor(ctx context.Context) channelJudge {
	if s.channelJudgeOverride != nil {
		return s.channelJudgeOverride
	}
	store, ok := s.store.(service.ChannelStorer)
	if !ok {
		return nil
	}
	settings, err := store.GetChannelSettings(ctx)
	if err != nil || settings == nil || strings.TrimSpace(settings.JudgeProvider) == "" {
		return nil
	}
	// A request carries only the access principal; the judge call executes
	// as the poster, so bind their execution identity first.
	ctx, err = s.bindRuntimePrincipal(ctx, "channels")
	if err != nil {
		slog.Warn("channel judge: bind poster identity", "error", err)
		return nil
	}
	ref := strings.TrimSpace(settings.JudgeProvider)
	providerKey, model := ref, ""
	if i := strings.Index(ref, "/"); i > 0 {
		providerKey, model = ref[:i], ref[i+1:]
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "providers.use", ResourceID: providerKey}); err != nil {
		return nil
	}
	info, err := s.getExecutionProviderInfo(ctx, providerKey)
	if err != nil {
		return nil
	}
	chatModel := model
	if chatModel == "" || chatModel == "auto" {
		chatModel = info.defaultModel
	}
	fallback := chatChannelJudge{provider: info.provider, model: chatModel, ctx: ctx}
	decider, ok := info.provider.(service.DecisionProvider)
	if !ok {
		return fallback
	}
	if model == "" {
		model = info.defaultModel
	}
	if model == "" {
		model = "auto"
	}
	return providerChannelJudge{provider: decider, model: model, ctx: ctx, fallback: &fallback}
}

// channelJudgeState renders what the judge reads: recent messages for
// context, then the message being decided, each labelled by author.
func channelJudgeState(context []string, latest string) string {
	var b strings.Builder
	if len(context) > 0 {
		b.WriteString("Conversation so far:\n")
		for _, line := range context {
			b.WriteString(clipChannelText(line, 500))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("Latest message:\n")
	b.WriteString(clipChannelText(latest, 2000))
	out := b.String()
	if len(out) > channelJudgeStateChars {
		// Keep the end (the latest message), starting on a rune boundary.
		cut := len(out) - channelJudgeStateChars
		for cut < len(out) && !utf8.RuneStart(out[cut]) {
			cut++
		}
		out = out[cut:]
	}
	return out
}

func channelHandleOf(names map[service.ChannelRef]string, ref service.ChannelRef) string {
	return channelHandle(names[ref])
}

// errNoJudge marks a decision taken without a judge.
var errNoJudge = errors.New("no channel judge configured")

// channelAddressees splits the agents a person's message mentions into
// those asked to act now and those only named. One mentioned agent never
// consults the judge. Without a judge, or when it fails, every mentioned
// agent is addressed: missing a request costs more than an extra answer.
func (s *Server) channelAddressees(ctx context.Context, judge channelJudge, names map[service.ChannelRef]string, context []string, msg *service.ChannelMessage, agents []service.ChannelRef) (addressed, referenced []service.ChannelRef, routing *service.ChannelRouting) {
	if len(agents) < 2 {
		return agents, nil, nil
	}
	if judge == nil {
		return agents, nil, &service.ChannelRouting{By: "fallback", Picked: agents, Reason: errNoJudge.Error()}
	}
	author := names[service.ChannelRef{Kind: msg.AuthorKind, ID: msg.AuthorID}]
	state := channelJudgeState(context, "["+author+"]: "+msg.Content)
	questions := map[string]string{}
	for i, a := range agents {
		questions[fmt.Sprintf("a%d", i)] = fmt.Sprintf("In the latest message, %s asks %s (an AI agent) to do something or to answer now, rather than only naming it, crediting it, or saying what it did or will do later.", author, channelHandleOf(names, a))
	}
	scores, err := judge.Noul(ctx, state, questions)
	if err != nil {
		return agents, nil, &service.ChannelRouting{By: "fallback", Picked: agents, Reason: "judge failed: " + clipChannelText(err.Error(), 200)}
	}
	routing = &service.ChannelRouting{By: "judge", Scores: map[string]float64{}}
	for i, a := range agents {
		p := scores[fmt.Sprintf("a%d", i)]
		routing.Scores[a.ID] = p
		if p >= channelAddresseeThreshold {
			addressed = append(addressed, a)
		} else {
			referenced = append(referenced, a)
		}
	}
	// A judge that reads nobody as asked is more likely wrong than a person
	// mentioning several agents for nothing.
	if len(addressed) == 0 {
		routing.By, routing.Reason = "fallback", "judge read nobody as asked"
		return agents, nil, routing
	}
	routing.Picked = addressed
	return addressed, referenced, routing
}

// channelRoute picks the agents that answer a person's message nobody
// mentioned. Candidates are chosen by code (agent members with auto-reply);
// the judge only scores them; rules answer when there is no judge.
func (s *Server) channelRoute(ctx context.Context, judge channelJudge, names map[service.ChannelRef]string, ch *service.Channel, history []service.ChannelMessage, msg *service.ChannelMessage) service.ChannelRouting {
	var candidates []service.ChannelRef
	people := 0
	for _, m := range ch.Members {
		switch {
		case m.Kind == service.ChannelMemberAgent && m.AutoReply:
			candidates = append(candidates, service.ChannelRef{Kind: m.Kind, ID: m.ID})
		case m.Kind == service.ChannelMemberUser:
			people++
		}
	}
	if len(candidates) == 0 {
		return service.ChannelRouting{By: "none", Picked: []service.ChannelRef{}, Reason: "no agent here answers unmentioned messages"}
	}
	isCandidate := func(id string) bool {
		for _, c := range candidates {
			if c.ID == id {
				return true
			}
		}
		return false
	}

	// Rule: a reply in a thread where exactly one candidate agent answered
	// continues that conversation.
	if msg.ThreadRootID != "" {
		spoke := map[string]bool{}
		for _, h := range history {
			if h.AuthorKind == service.ChannelMemberAgent && h.Status == service.ChannelMessagePosted && isCandidate(h.AuthorID) {
				spoke[h.AuthorID] = true
			}
		}
		if len(spoke) == 1 {
			for id := range spoke {
				ref := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: id}
				return service.ChannelRouting{By: "rule:reply", Picked: []service.ChannelRef{ref}, Reason: "a reply in a thread " + channelHandleOf(names, ref) + " answered"}
			}
		}
	}

	if judge != nil {
		author := names[service.ChannelRef{Kind: msg.AuthorKind, ID: msg.AuthorID}]
		var lines []string
		for _, h := range history {
			if h.ID == msg.ID || h.Status != service.ChannelMessagePosted || h.DeletedAt != "" {
				continue
			}
			lines = append(lines, channelAuthorLabel(h.AuthorKind, names[service.ChannelRef{Kind: h.AuthorKind, ID: h.AuthorID}])+": "+h.Content)
		}
		state := channelJudgeState(lines, "["+author+"]: "+msg.Content)
		questions := map[string]string{
			"need": fmt.Sprintf("The latest message from %s needs an answer or action from an AI agent; it is not small talk, a greeting, or a message meant for another person.", author),
		}
		for i, c := range candidates {
			questions[fmt.Sprintf("c%d", i)] = fmt.Sprintf("The latest message is for %s (an AI agent): it addresses it by name or role, asks something within its job, or continues a conversation it was part of.", channelHandleOf(names, c))
		}
		scores, err := judge.Noul(ctx, state, questions)
		if err == nil {
			routing := service.ChannelRouting{By: "judge", Scores: map[string]float64{"_needs_agent": scores["need"]}, Picked: []service.ChannelRef{}}
			type scored struct {
				ref service.ChannelRef
				p   float64
			}
			var ranked []scored
			for i, c := range candidates {
				p := scores[fmt.Sprintf("c%d", i)]
				routing.Scores[c.ID] = p
				if p >= channelRouterThreshold {
					ranked = append(ranked, scored{c, p})
				}
			}
			if scores["need"] < channelRouterThreshold {
				routing.Reason = "does not need an agent"
				return routing
			}
			for i := 1; i < len(ranked); i++ {
				for j := i; j > 0 && ranked[j].p > ranked[j-1].p; j-- {
					ranked[j], ranked[j-1] = ranked[j-1], ranked[j]
				}
			}
			for _, r := range ranked {
				if len(routing.Picked) >= service.ChannelRouterMaxAgents {
					break
				}
				routing.Picked = append(routing.Picked, r.ref)
			}
			if len(routing.Picked) == 0 {
				routing.Reason = "no agent is a clear fit"
			}
			return routing
		}
		// Fall through to the rules when the judge fails.
		if rule, ok := channelAloneRule(candidates, people, names); ok {
			rule.Reason += " (judge failed)"
			return rule
		}
		return service.ChannelRouting{By: "none", Picked: []service.ChannelRef{}, Reason: "judge failed: " + clipChannelText(err.Error(), 200)}
	}
	if rule, ok := channelAloneRule(candidates, people, names); ok {
		return rule
	}
	return service.ChannelRouting{By: "none", Picked: []service.ChannelRef{}, Reason: "no judge configured; mention an agent with @"}
}

// channelAloneRule: a person alone in a channel with exactly one auto-reply
// agent is talking to it.
func channelAloneRule(candidates []service.ChannelRef, people int, names map[service.ChannelRef]string) (service.ChannelRouting, bool) {
	if len(candidates) == 1 && people == 1 {
		return service.ChannelRouting{By: "rule:alone", Picked: candidates, Reason: "the only person here, with " + channelHandleOf(names, candidates[0])}, true
	}
	return service.ChannelRouting{}, false
}

// chatChannelJudge asks a chat model for the probabilities when the judge
// provider cannot take System 1 decisions. One short call: no tools, JSON
// out, low temperature. Slower than a decision model, so it gets more time.
type chatChannelJudge struct {
	provider service.LLMProvider
	model    string
	ctx      context.Context
}

const channelChatJudgeTimeout = 20 * time.Second

func (j chatChannelJudge) Noul(ctx context.Context, state string, questions map[string]string) (map[string]float64, error) {
	if j.provider == nil || j.model == "" {
		return nil, fmt.Errorf("the judge provider has no chat model")
	}
	ctx, release := boundJudgeContext(ctx, j.ctx)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, channelChatJudgeTimeout)
	defer cancel()
	ids := make([]string, 0, len(questions))
	for id := range questions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	b.WriteString("Read the conversation and estimate, for each statement, the probability (0 to 1) that it is true of the latest message.\n\n")
	b.WriteString(state)
	b.WriteString("\n\nStatements:\n")
	for _, id := range ids {
		fmt.Fprintf(&b, "%s: %s\n", id, questions[id])
	}
	b.WriteString("\nAnswer with one JSON object mapping each statement ID to its probability, for example {\"")
	b.WriteString(ids[0])
	b.WriteString("\": 0.8}. No other text.")
	temp := 0.0
	resp, err := j.provider.Chat(ctx, j.model, []service.Message{
		{Role: "system", Content: "You classify messages in a team chat. You only output JSON."},
		{Role: "user", Content: b.String()},
	}, nil, &service.ChatOptions{Temperature: &temp, ResponseFormat: map[string]any{"type": "json_object"}})
	if err != nil {
		return nil, err
	}
	scores, err := parseChatJudgeScores(resp.Content)
	if err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(ids))
	for _, id := range ids {
		p, ok := scores[id]
		if !ok {
			return nil, fmt.Errorf("judge gave no probability for %q", id)
		}
		out[id] = p
	}
	return out, nil
}

// parseChatJudgeScores reads {"id": p} from a model answer, tolerating a
// code fence or text around the object and percentages.
func parseChatJudgeScores(text string) (map[string]float64, error) {
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if start < 0 || end <= start {
		return nil, fmt.Errorf("judge answer is not JSON")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(text[start:end+1]), &raw); err != nil {
		return nil, fmt.Errorf("judge answer is not JSON: %w", err)
	}
	out := make(map[string]float64, len(raw))
	for id, v := range raw {
		var p float64
		switch t := v.(type) {
		case float64:
			p = t
		case string:
			f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(t), "%"), 64)
			if err != nil {
				continue
			}
			p = f
		case map[string]any:
			f, ok := noulProbability(t)
			if !ok {
				continue
			}
			p = f
		default:
			continue
		}
		if p > 1 && p <= 100 {
			p /= 100
		}
		if p >= 0 && p <= 1 {
			out[id] = p
		}
	}
	return out, nil
}
