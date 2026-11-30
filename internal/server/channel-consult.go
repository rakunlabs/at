package server

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/workflow"
)

const (
	channelConsultToolName = "ask_agent"
	// channelConsultLimit bounds consultations in one channel run.
	channelConsultLimit   = 4
	channelConsultTimeout = 90 * time.Second
	channelConsultInput   = 16384
)

// channelConsultState is per run: the roster the tool offers, how many
// consultations remain and who was asked (shown on the answer).
type channelConsultState struct {
	channelID string
	roster    map[string]*service.Agent
	used      atomic.Int32
	mu        sync.Mutex
	asked     []string
}

type channelConsultKey struct{}

func contextWithChannelConsult(ctx context.Context, st *channelConsultState) context.Context {
	return context.WithValue(ctx, channelConsultKey{}, st)
}

func channelConsultFromContext(ctx context.Context) *channelConsultState {
	st, _ := ctx.Value(channelConsultKey{}).(*channelConsultState)
	return st
}

func (st *channelConsultState) consulted() []string {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]string(nil), st.asked...)
}

// channelConsultTool offers the other agent members of the channel for a
// private question. Nothing is posted; the asking agent owns its answer.
// ctx is the run's bound execution context: agents the person may not run
// are left out rather than offered and refused.
func channelConsultTool(ctx context.Context, st *channelConsultState) *service.Tool {
	if st == nil || len(st.roster) == 0 {
		return nil
	}
	ids := make([]string, 0, len(st.roster))
	var lines []string
	for _, id := range slices.Sorted(maps.Keys(st.roster)) {
		a := st.roster[id]
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: id}) != nil ||
			workflow.AuthorizeToolHandler(ctx, channelConsultToolName, "agent", "", id) != nil {
			continue
		}
		ids = append(ids, id)
		desc := strings.TrimSpace(a.Config.Description)
		if desc == "" {
			desc = "no description"
		}
		lines = append(lines, fmt.Sprintf("%s: %s — %s", id, a.Name, clipChannelText(desc, 160)))
	}
	if len(ids) == 0 {
		return nil
	}
	return &service.Tool{
		Name: channelConsultToolName,
		Description: "Privately ask another agent in this channel for advice or a review, without posting anything. One text-only answer: it has no tools, files or channel history, so include everything it needs. You still write the reply yourself. " +
			fmt.Sprintf("At most %d per answer. Agents:\n", channelConsultLimit) + strings.Join(lines, "\n"),
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent_id": map[string]any{"type": "string", "enum": ids},
				"question": map[string]any{"type": "string", "description": "A focused question."},
				"context":  map[string]any{"type": "string", "description": "Text and facts it needs; it cannot see the channel."},
			},
			"required": []string{"agent_id", "question"},
		},
	}
}

// newChannelConsultState lists agent members the run may consult: other
// agents in the channel the person can use.
func (s *Server) newChannelConsultState(ctx context.Context, ch *service.Channel, self string) *channelConsultState {
	st := &channelConsultState{channelID: ch.ID, roster: map[string]*service.Agent{}}
	if s.agentStore == nil {
		return st
	}
	for _, m := range ch.Members {
		if m.Kind != service.ChannelMemberAgent || m.ID == self || len(st.roster) >= 12 {
			continue
		}
		if a, err := s.agentStore.GetAgent(ctx, m.ID); err == nil && a != nil {
			st.roster[a.ID] = a
		}
	}
	return st
}

// consultChannelAgent asks one agent once, as the person the run acts for:
// the consultant's provider, budget and execution admission apply.
func (s *Server) consultChannelAgent(ctx context.Context, st *channelConsultState, callerID string, args map[string]any, observation agentloop.ObservationContext, parentObservationID string) (string, error) {
	target, _ := args["agent_id"].(string)
	question, _ := args["question"].(string)
	background, _ := args["context"].(string)
	agent := st.roster[target]
	if agent == nil || target == callerID || strings.TrimSpace(question) == "" {
		return "", fmt.Errorf("ask_agent needs another agent of this channel and a question")
	}
	if len(question)+len(background) > channelConsultInput {
		return "", fmt.Errorf("question and context exceed %d bytes; send a focused excerpt", channelConsultInput)
	}
	if st.used.Add(1) > channelConsultLimit {
		st.used.Add(-1)
		return "", fmt.Errorf("no consultations left for this answer; decide with what you have")
	}
	// A refused attempt (admission, provider, budget) consulted nobody and
	// gives its slot back; an attempted consultation keeps it.
	admitted := false
	defer func() {
		if !admitted {
			st.used.Add(-1)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, channelConsultTimeout)
	defer cancel()
	// The same admission as organization consultation: the consultant must
	// still be a member of this channel, and the person must be allowed to
	// run it and use its provider.
	if err := s.channelConsultStillMember(ctx, st, target); err != nil {
		return "", err
	}
	if err := workflow.AuthorizeToolHandler(ctx, channelConsultToolName, "agent", "", target); err != nil {
		return "", err
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: target}); err != nil {
		return "", err
	}
	live, err := s.agentStore.GetAgent(ctx, target)
	if err != nil || live == nil {
		return "", fmt.Errorf("that agent is no longer available")
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "providers.use", ResourceID: live.Config.Provider}); err != nil {
		return "", err
	}
	info, err := s.getExecutionProviderInfo(ctx, live.Config.Provider)
	if err != nil {
		return "", fmt.Errorf("resolve %s's provider: %w", live.Name, err)
	}
	if check := s.checkBudgetFunc(); check != nil {
		if err := check(ctx, target); err != nil {
			return "", err
		}
	}
	admitted = true
	answer, err := s.consultAgentOnce(ctx, agentConsultation{
		agent: live, info: &info, usageSource: "channels",
		system:      live.Config.SystemPrompt + "\n\nAnother agent in a team channel is asking you privately for advice. Give one concise answer based only on what it supplied. You have no tools and cannot see the channel. Do not claim to have run tools or read files. Say what is missing or uncertain. It writes the reply to the people itself.",
		user:        question + "\n\nContext:\n" + background,
		interaction: "channel_consultation", name: channelConsultToolName, callerID: callerID,
		observation: observation, parentObservationID: parentObservationID,
	})
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	if !slices.Contains(st.asked, target) {
		st.asked = append(st.asked, target)
	}
	st.mu.Unlock()
	return answer, nil
}

// channelConsultStillMember re-reads the channel: the consultant may have
// been removed since the run started.
func (s *Server) channelConsultStillMember(ctx context.Context, st *channelConsultState, agentID string) error {
	store, ok := s.store.(service.ChannelStorer)
	if !ok || st.channelID == "" {
		return fmt.Errorf("that agent is no longer in this channel")
	}
	ch, err := store.GetChannel(ctx, st.channelID)
	if err != nil {
		return fmt.Errorf("that agent is no longer in this channel")
	}
	for _, m := range ch.Members {
		if m.Kind == service.ChannelMemberAgent && m.ID == agentID {
			return nil
		}
	}
	return fmt.Errorf("that agent is no longer in this channel")
}
