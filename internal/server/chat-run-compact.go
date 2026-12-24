package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/loopgov"
)

const (
	chatRunCompactTimeout = 5 * time.Minute
	// chatCompactRetries is how often a summary request the provider finds
	// too long is sent again as a shorter transcript.
	chatCompactRetries = 4
)

// compact replaces what the model sees with a checkpoint (a summary and the
// newest messages as text), stored as a compaction message like the page's.
// Nothing is deleted: earlier rows stay in the transcript. systemPrompt and
// the tools are those of the run, so the request reuses the prompt cache.
func (c *chatRun) compact(ctx context.Context, systemPrompt string) error {
	c.events.send(map[string]any{"type": "tool_progress", "content": "compacting the conversation"})
	ctx, cancel := context.WithTimeout(ctx, chatRunCompactTimeout)
	defer cancel()
	window := c.window
	if window <= 0 {
		window = chatUnknownWindow
	}
	messages := compactionMessages(c.history)
	ceiling := chatCompactionCeiling(window)
	start, recent := compactionTail(messages, min(chatCompactKeep, ceiling/4))
	prompt := chatCompactionPrompt(len(messages) > 0 && isChatCheckpoint(messages[0].Text))
	request := c.latestRequest()

	usage := &chatCompactUsage{}
	target := ceiling
	var summary string
	err := errChatCompactAsText
	if !c.overflow && c.contextTokens() <= chatSummaryRoom(window) {
		summary, err = c.summarize(ctx, systemPrompt, c.history, c.tools, prompt, usage)
	} else if c.overflow {
		target = min(ceiling, c.contextTokens()*85/100)
	}
	for try := 0; try <= chatCompactRetries && chatCompactTooLong(err); try++ {
		transcript := compactionTranscript(messages[:start], target)
		summary, err = c.summarize(ctx, systemPrompt, nil, nil, transcript+"\n\n"+prompt, usage)
		target = target * 7 / 10
	}
	if err != nil {
		return err
	}
	if err := c.appendAssistant(ctx, map[string]any{"content": chatCheckpoint(summary, recent), "compaction": true}, usage.stored()); err != nil {
		return err
	}
	if err := c.appendUser(ctx, continueAfterCompaction(request)); err != nil {
		return err
	}
	c.reported, c.reportedAt = 0, 0
	c.history = slices.Clone(c.history[len(c.history)-2:])
	c.history[0].Role = "user"
	return nil
}

var errChatCompactAsText = errors.New("the conversation has to be sent as text")

func chatCompactTooLong(err error) bool {
	return err != nil && (errors.Is(err, errChatCompactAsText) || loopgov.IsContextOverflowError(err) ||
		chatPayloadPattern.MatchString(err.Error()) || chatMediaCountPattern.MatchString(err.Error()))
}

type chatCompactUsage struct {
	prompt, completion int
	cents              float64
	priced             bool
}

func (u *chatCompactUsage) stored() map[string]any {
	out := map[string]any{"prompt": u.prompt, "completion": u.completion}
	if u.priced {
		out["cost_cents"] = u.cents
	}
	return out
}

// summarize asks for the summary; a reply that ignores the template gets one
// reminder.
func (c *chatRun) summarize(ctx context.Context, systemPrompt string, history []wire.OpenAIMessage, tools []service.Tool, prompt string, usage *chatCompactUsage) (string, error) {
	provider, providerType, err := c.resolveProvider(ctx)
	if err != nil {
		return "", err
	}
	var request []wire.OpenAIMessage
	if systemPrompt != "" {
		request = append(request, wire.OpenAIMessage{Role: "system", Content: jsonString(systemPrompt)})
	}
	request = append(append(request, history...), wire.OpenAIMessage{Role: "user", Content: jsonString(prompt)})
	fullModel := c.providerKey + "/" + c.model
	for range 2 {
		messages, _ := c.server.buildProviderMessages(providerType, request, nil)
		resp, _, latency, err := agentloop.CallProviderStream(ctx, nil, provider, c.model, "chats:"+c.conversationID, c.conversationID, messages, tools, c.setup.ReasoningEffort, func(agentloop.StreamDelta) {})
		if err != nil {
			c.server.recordUsageAsync(ctx, nil, fullModel, service.Usage{}, latency, "error", classifyHTTPError(err), err.Error())
			return "", err
		}
		c.server.recordUsageAsync(ctx, nil, fullModel, resp.Usage, latency, "ok", "", "")
		usage.prompt += resp.Usage.TotalInputTokens()
		usage.completion += resp.Usage.CompletionTokens
		if cost, ok := c.server.estimateGatewayUsageCost(context.WithoutCancel(ctx), c.providerKey, c.model, fullModel, resp.Usage, callStartedAt(latency)); ok {
			usage.cents += cost
			usage.priced = true
		}
		if resp.FinishReason == "length" {
			return "", errors.New("the summary reached the output token limit")
		}
		if isStructuredSummary(resp.Content) {
			return resp.Content, nil
		}
		request = append(request, wire.OpenAIMessage{Role: "user", Content: jsonString(chatCompactionPrompts.Nudge)})
	}
	return "", fmt.Errorf("the model did not write a summary in the required format")
}

// latestRequest is the person's newest own message.
func (c *chatRun) latestRequest() string {
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role != "user" {
			continue
		}
		if text := extractChatRunText(c.history[i].Content); text != chatGoalReminder && !isChatCheckpoint(text) {
			return text
		}
	}
	return ""
}
