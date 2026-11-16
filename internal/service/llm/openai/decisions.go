package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// DefaultDecisionModel is the only model OpenAI's Decisions API accepts today.
const DefaultDecisionModel = "gpt-6-luna"

// decisionControlKeys are System 1 controls (laya-serve, Jev) that OpenAI
// does not accept; forwarding them would turn a portable request into a 400.
var decisionControlKeys = map[string]bool{
	"model": true, "input": true, "questions": true, "state": true,
	"max_len": true, "head_max_len": true, "lang": true, "lang_guess": true,
	"task": true, "min_confidence": true, "hooks": true,
}

// Decide implements service.DecisionProvider against POST /v1/decisions.
//
// AT's question set is a map keyed by question ID with the System 1
// vocabulary (choice/score/noul + criteria); OpenAI takes an array of named
// questions (choice/score/predicate + choices/levels). Both shapes are
// accepted here, and answers come back keyed by question ID so every AT
// consumer (gateway, decide tool, workflow node, channel judge) reads them
// the same way regardless of the upstream.
func (p *Provider) Decide(ctx context.Context, req service.DecisionRequest) (*service.DecisionResponse, error) {
	if err := service.ValidateDecisionRequest(req); err != nil {
		return nil, &service.UpstreamError{Provider: "openai", StatusCode: http.StatusBadRequest, Code: "invalid_question", Message: err.Error(), Underlying: err}
	}
	model := req.Model
	// Callers that name no model fall back to the provider's default, which
	// on an OpenAI provider is a chat model the Decisions API rejects.
	if model == "" || model == "auto" || (model == p.Model && !strings.HasPrefix(model, DefaultDecisionModel)) {
		model = DefaultDecisionModel
	}

	ids := make([]string, 0, len(req.Questions))
	for id := range req.Questions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	questions := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		q, err := openAIDecisionQuestion(id, req.Questions[id].(map[string]any))
		if err != nil {
			return nil, &service.UpstreamError{Provider: "openai", StatusCode: http.StatusBadRequest, Code: "invalid_question", Message: err.Error(), Underlying: err}
		}
		questions = append(questions, q)
	}

	body := make(map[string]any, len(req.Options)+3)
	for k, v := range req.Options {
		if !decisionControlKeys[k] && v != nil {
			body[k] = v
		}
	}
	body["model"] = model
	body["input"] = openAIDecisionInput(req.State)
	body["questions"] = questions

	weight := 1
	if data, err := json.Marshal(body); err == nil {
		weight = max(1, len(data)/4)
	}
	release, err := p.limiter.Acquire(ctx, weight)
	if err != nil {
		return nil, err
	}
	defer release()

	var raw map[string]any
	if err := p.doJSON(ctx, http.MethodPost, p.apiURL("/decisions"), body, &raw); err != nil {
		return nil, fmt.Errorf("decisions: %w", err)
	}
	list, ok := raw["answers"].([]any)
	if !ok {
		return nil, &service.UpstreamError{Provider: "openai", StatusCode: http.StatusBadGateway, Message: "decisions response has no answers array"}
	}

	answers := make(map[string]any, len(list))
	for i, item := range list {
		answer, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := answer["name"].(string)
		if name == "" && i < len(ids) {
			// Answers are returned in question order.
			name = ids[i]
		}
		if name == "" {
			continue
		}
		answers[name] = normalizeDecisionAnswer(answer)
	}

	out := &service.DecisionResponse{Model: model, Answers: answers, Raw: raw}
	if m, ok := raw["model"].(string); ok && m != "" {
		out.Model = m
	}
	// The gateway returns Raw verbatim; give it the keyed form callers of
	// /gateway/v1/decisions already read, keeping OpenAI's array alongside.
	raw["answers_list"] = list
	raw["answers"] = answers
	if usage, ok := raw["usage"].(map[string]any); ok {
		out.Usage = decisionUsage(usage)
	}
	return out, nil
}

// openAIDecisionQuestion converts one AT question to OpenAI's shape. Native
// OpenAI fields (choices, levels, predicate) pass through untouched.
func openAIDecisionQuestion(id string, q map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(q)+1)
	for k, v := range q {
		if k != "criteria" {
			out[k] = v
		}
	}
	out["name"] = id
	typ, _ := q["type"].(string)

	switch typ {
	case "noul", "predicate":
		out["type"] = "predicate"
	case "choice":
		if _, ok := q["choices"]; ok {
			break
		}
		choices, err := criteriaChoices(q["criteria"])
		if err != nil {
			return nil, fmt.Errorf("question %q: %w", id, err)
		}
		out["choices"] = choices
	case "score":
		if _, ok := q["levels"]; ok {
			break
		}
		levels, err := criteriaLevels(q["criteria"])
		if err != nil {
			return nil, fmt.Errorf("question %q: %w", id, err)
		}
		out["levels"] = levels
	}
	if _, ok := out["instructions"]; !ok {
		return nil, fmt.Errorf("question %q: instructions are required", id)
	}
	return out, nil
}

// criteriaChoices maps {key: description} (sorted by key) or [key, ...].
func criteriaChoices(criteria any) ([]map[string]any, error) {
	switch c := criteria.(type) {
	case map[string]any:
		keys := make([]string, 0, len(c))
		for k := range c {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			choice := map[string]any{"value": k}
			if d, ok := c[k].(string); ok && d != "" {
				choice["description"] = d
			}
			out = append(out, choice)
		}
		return out, nil
	case []any:
		out := make([]map[string]any, 0, len(c))
		for _, v := range c {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("choice criteria entries must be strings")
			}
			out = append(out, map[string]any{"value": s})
		}
		return out, nil
	}
	return nil, fmt.Errorf("choice questions need criteria (an object of value → description) or choices")
}

// criteriaLevels maps an ordered [description, ...] list, lowest first.
// Each entry becomes the level label; an object entry may carry
// {label, description} explicitly.
func criteriaLevels(criteria any) ([]map[string]any, error) {
	list, ok := criteria.([]any)
	if !ok {
		return nil, fmt.Errorf("score questions need criteria (an ordered list, lowest first) or levels")
	}
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		switch l := v.(type) {
		case string:
			out = append(out, map[string]any{"label": l})
		case map[string]any:
			out = append(out, l)
		default:
			return nil, fmt.Errorf("score criteria entries must be strings or {label, description}")
		}
	}
	return out, nil
}

// openAIDecisionInput sends text as text and structured state as an
// input_json part, so JSON evidence is not flattened into a string.
func openAIDecisionInput(state any) any {
	switch s := state.(type) {
	case string:
		return s
	case map[string]any, []any:
		return []map[string]any{{
			"role":    "user",
			"content": []map[string]any{{"type": "input_json", "data": s}},
		}}
	}
	return fmt.Sprint(state)
}

// normalizeDecisionAnswer keeps OpenAI's fields and adds the System 1
// spellings AT consumers read: `noul` for predicates, and `low_confidence`
// on refusals so the decision node escalates instead of routing on nothing.
func normalizeDecisionAnswer(answer map[string]any) map[string]any {
	out := make(map[string]any, len(answer)+1)
	for k, v := range answer {
		out[k] = v
	}
	switch answer["type"] {
	case "predicate":
		if p, ok := answer["probability"].(float64); ok {
			out["noul"] = p
		}
	case "refusal":
		out["low_confidence"] = true
	}
	return out
}

func decisionUsage(usage map[string]any) service.Usage {
	input := intValue(usage["input_tokens"])
	var cached, written int
	if d, ok := usage["input_tokens_details"].(map[string]any); ok {
		cached = intValue(d["cached_tokens"])
		written = intValue(d["cache_write_tokens"])
	}
	// Cache reads and writes are included in input_tokens; PromptTokens is
	// the uncached remainder so each bucket is priced once.
	prompt := max(0, input-cached-written)
	return service.Usage{
		PromptTokens:     prompt,
		CacheReadTokens:  cached,
		CacheWriteTokens: written,
		CompletionTokens: intValue(usage["output_tokens"]),
		TotalTokens:      intValue(usage["total_tokens"]),
	}
}

func intValue(v any) int {
	if f, ok := v.(float64); ok && f > 0 {
		return int(f)
	}
	return 0
}
