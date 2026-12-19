package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/gateway/wire"

	"github.com/rakunlabs/at/internal/service"
)

func TestResponsesFlatToolsAndChoice(t *testing.T) {
	var req responsesRequest
	err := json.Unmarshal([]byte(`{"tools":[{"type":"function","name":"lookup","description":"Look up","strict":true,"parameters":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}}],"tool_choice":{"type":"function","name":"lookup"}}`), &req)
	if err != nil {
		t.Fatal(err)
	}
	tools, _ := translateResponsesTools(req.Tools)
	if len(tools) != 1 || tools[0].Name != "lookup" || tools[0].Strict == nil || !*tools[0].Strict || tools[0].InputSchema["additionalProperties"] != false {
		t.Fatalf("flat Responses tool lost: %+v", tools)
	}
	opts := responsesRequestToChatOptions(&req)
	choice := opts.ToolChoice.(map[string]any)
	if choice["type"] != "function" || choice["function"].(map[string]any)["name"] != "lookup" {
		t.Fatalf("tool choice not translated: %#v", choice)
	}
}

func TestResponsesMediaReachesAnthropic(t *testing.T) {
	msg, err := responsesMessageItemToOpenAI(map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "input_text", "text": "review"},
		map[string]any{"type": "input_file", "filename": "a.pdf", "file_data": "data:application/pdf;base64,cGRm"},
		map[string]any{"type": "input_image", "image_url": "data:image/png;base64,aW1n", "detail": "high"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	blocks := wire.ConvertOpenAIContentToAnthropic(msg.Content)
	if len(blocks) != 3 || blocks[1].Type != "document" || blocks[1].Source.Data != "cGRm" || blocks[2].Type != "image" {
		t.Fatalf("media lost: %+v", blocks)
	}
	var parts []map[string]any
	if err := json.Unmarshal(msg.Content, &parts); err != nil {
		t.Fatal(err)
	}
	if parts[2]["image_url"].(map[string]any)["detail"] != "high" {
		t.Fatal("image detail lost")
	}
}

func TestResponsesInputPreservesEncryptedReasoningForFunctionCall(t *testing.T) {
	raw := json.RawMessage(`[
		{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque-state"},
		{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"query\":\"go\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"result"}
	]`)
	messages, err := responsesInputToOpenAIMessages(raw, "")
	if err != nil {
		t.Fatalf("responsesInputToOpenAIMessages: %v", err)
	}
	if len(messages) != 2 || len(messages[0].ToolCalls) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
	signature := messages[0].ToolCalls[0].ThoughtSignature
	if signature == "" {
		t.Fatal("encrypted reasoning was not attached to the function call")
	}
	var item map[string]any
	if err := json.Unmarshal([]byte(signature), &item); err != nil || item["encrypted_content"] != "opaque-state" {
		t.Fatalf("thought signature = %q, error = %v", signature, err)
	}
}

func TestBuildResponsesResponseIncludesEncryptedReasoning(t *testing.T) {
	signature := `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque-state"}`
	response := buildResponsesResponse("codex", nil, nil, &service.LLMResponse{
		ReasoningContent: "summary",
		ToolCalls: []service.ToolCall{{
			ID:               "call_1",
			Name:             "lookup",
			ThoughtSignature: signature,
		}},
	}, nil)
	if len(response.Output) != 2 || response.Output[0].Type != "reasoning" || response.Output[0].EncryptedContent != "opaque-state" {
		t.Fatalf("output = %#v", response.Output)
	}
	if len(response.Output[0].Summary) != 1 || response.Output[0].Summary[0].Text != "summary" {
		t.Fatalf("reasoning summary = %#v", response.Output[0].Summary)
	}
}

func TestResponsesRoundTripPreservesMultipleReasoningToolPairs(t *testing.T) {
	response := buildResponsesResponse("codex", nil, nil, &service.LLMResponse{
		ToolCalls: []service.ToolCall{
			{ID: "call_1", Name: "first", ThoughtSignature: `{"type":"reasoning","id":"rs_1","encrypted_content":"state-1"}`},
			{ID: "call_2", Name: "second", ThoughtSignature: `{"type":"reasoning","id":"rs_2","encrypted_content":"state-2"}`},
		},
	}, nil)
	if len(response.Output) != 4 || response.Output[0].EncryptedContent != "state-1" || response.Output[1].CallID != "call_1" ||
		response.Output[2].EncryptedContent != "state-2" || response.Output[3].CallID != "call_2" {
		t.Fatalf("interleaved output = %#v", response.Output)
	}
	raw, err := json.Marshal(response.Output)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	messages, err := responsesInputToOpenAIMessages(raw, "")
	if err != nil {
		t.Fatalf("responsesInputToOpenAIMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].ToolCalls[0].ThoughtSignature == "" || messages[1].ToolCalls[0].ThoughtSignature == "" {
		t.Fatalf("round-tripped messages = %#v", messages)
	}
	if messages[0].ToolCalls[0].ID != "call_1" || messages[1].ToolCalls[0].ID != "call_2" {
		t.Fatalf("tool calls were reordered: %#v", messages)
	}
}

// Custom (freeform) tools — Codex's apply_patch is the usual one — used to be
// translated as nameless function tools. They now reach the provider as a
// one-string-argument function and come back as custom_tool_call items.
func TestResponsesCustomToolRoundTrip(t *testing.T) {
	var req responsesRequest
	if err := json.Unmarshal([]byte(`{"tools":[
		{"type":"custom","name":"apply_patch","description":"Patch files","format":{"type":"grammar","syntax":"lark","definition":"start: \"*** Begin Patch\""}},
		{"type":"web_search"}
	]}`), &req); err != nil {
		t.Fatal(err)
	}
	tools, custom := translateResponsesTools(req.Tools)
	if len(tools) != 1 || tools[0].Name != "apply_patch" || !custom["apply_patch"] {
		t.Fatalf("tools = %+v custom = %v", tools, custom)
	}
	if !strings.Contains(tools[0].Description, "*** Begin Patch") {
		t.Fatalf("grammar not shown to the model: %q", tools[0].Description)
	}
	if _, ok := tools[0].InputSchema["properties"].(map[string]any)[customToolInputKey]; !ok {
		t.Fatalf("schema = %#v", tools[0].InputSchema)
	}

	out := buildResponsesResponse("m", nil, nil, &service.LLMResponse{ToolCalls: []service.ToolCall{
		{ID: "call_1", Name: "apply_patch", Arguments: map[string]any{customToolInputKey: "*** Begin Patch\n"}},
	}}, custom)
	if len(out.Output) != 1 || out.Output[0].Type != "custom_tool_call" || out.Output[0].Input != "*** Begin Patch\n" || out.Output[0].Arguments != "" {
		t.Fatalf("output = %#v", out.Output)
	}

	messages, err := responsesInputToOpenAIMessages(json.RawMessage(`[
		{"type":"custom_tool_call","call_id":"call_1","name":"apply_patch","input":"*** Begin Patch\n"},
		{"type":"custom_tool_call_output","call_id":"call_1","output":"Done"}
	]`), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].ToolCalls[0].Function.Arguments != `{"input":"*** Begin Patch\n"}` || messages[1].ToolCallID != "call_1" {
		t.Fatalf("messages = %#v", messages)
	}
}

// A function_call_output carrying a content array (a screenshot) used to be
// read as a string, so the model received an empty result.
func TestResponsesToolOutputArray(t *testing.T) {
	messages, err := responsesInputToOpenAIMessages(json.RawMessage(`[
		{"type":"function_call","call_id":"c1","name":"shot","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":[
			{"type":"input_text","text":"page"},
			{"type":"input_image","image_url":"data:image/png;base64,aW1n"}
		]}
	]`), "")
	if err != nil {
		t.Fatal(err)
	}
	var parts []map[string]any
	if err := json.Unmarshal(messages[1].Content, &parts); err != nil {
		t.Fatalf("tool content %s: %v", messages[1].Content, err)
	}
	if len(parts) != 2 || parts[0]["text"] != "page" || parts[1]["type"] != "image_url" {
		t.Fatalf("parts = %#v", parts)
	}
	blocks := wire.ConvertOpenAIContentToAnthropic(json.RawMessage(`[{"type":"input_audio","input_audio":{"data":"AA","format":"wav"}}]`))
	if len(blocks) != 1 || blocks[0].Type != "audio" {
		t.Fatalf("audio blocks = %+v", blocks)
	}
}

func TestResponsesInputItems(t *testing.T) {
	audio, err := responsesMessageItemToOpenAI(map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "input_audio", "audio_url": "data:audio/mpeg;base64,AAA"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audio.Content), `"input_audio":{"data":"AAA","format":"mp3"}`) {
		t.Fatalf("audio part = %s", audio.Content)
	}

	// Hosted tool calls ran on OpenAI's servers and are skipped, not a 400.
	messages, err := responsesInputToOpenAIMessages(json.RawMessage(`[
		{"type":"web_search_call","id":"ws_1","status":"completed"},
		{"type":"message","role":"user","content":"hi"}
	]`), "")
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %#v, err = %v", messages, err)
	}
	if _, err := responsesInputToOpenAIMessages(json.RawMessage(`[{"type":"item_reference","id":"msg_1"}]`), ""); err == nil || !strings.Contains(err.Error(), "does not keep") {
		t.Fatalf("item_reference error = %v", err)
	}

	background := true
	for _, tt := range []struct {
		req   responsesRequest
		param string
	}{
		{responsesRequest{PreviousResponseID: "resp_1"}, "previous_response_id"},
		{responsesRequest{Conversation: json.RawMessage(`"conv_1"`)}, "conversation"},
		{responsesRequest{Background: &background}, "background"},
		{responsesRequest{Conversation: json.RawMessage(`null`)}, ""},
	} {
		if param, _ := responsesStatefulParam(&tt.req); param != tt.param {
			t.Errorf("stateful param = %q want %q", param, tt.param)
		}
	}
}

func TestResponsesNewOptions(t *testing.T) {
	var req responsesRequest
	if err := json.Unmarshal([]byte(`{
		"reasoning":{"effort":"high","summary":"detailed"},
		"text":{"verbosity":"low"},
		"service_tier":"priority","prompt_cache_key":"k","safety_identifier":"u1","max_tool_calls":3,
		"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"b"}]},
		"tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}]
	}`), &req); err != nil {
		t.Fatal(err)
	}
	tools, _ := translateResponsesTools(req.Tools)
	tools, req.ToolChoice = filterAllowedTools(tools, req.ToolChoice)
	opts := responsesRequestToChatOptions(&req)
	if opts.ReasoningSummary != "detailed" || opts.Verbosity != "low" || opts.ServiceTier != "priority" ||
		opts.PromptCacheKey != "k" || opts.SafetyIdentifier != "u1" || opts.MaxToolCalls == nil || *opts.MaxToolCalls != 3 {
		t.Fatalf("options = %+v", opts)
	}
	if len(tools) != 1 || tools[0].Name != "b" || opts.ToolChoice != "required" {
		t.Fatalf("allowed_tools: tools = %+v choice = %#v", tools, opts.ToolChoice)
	}
}

type responsesSSEEvent struct {
	name string
	data map[string]any
}

func readResponsesSSE(t *testing.T, body string) []responsesSSEEvent {
	t.Helper()
	var events []responsesSSEEvent
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var event responsesSSEEvent
		for _, line := range strings.Split(block, "\n") {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event.name = name
			} else if data, ok := strings.CutPrefix(line, "data: "); ok {
				if err := json.Unmarshal([]byte(data), &event.data); err != nil {
					t.Fatalf("event data %q: %v", data, err)
				}
			}
		}
		events = append(events, event)
	}
	return events
}

// The streaming protocol clients (the OpenAI SDKs' stream accumulators, Codex)
// rely on: sequence numbers, content parts, reasoning summary deltas, custom
// tool input events, unique output indexes, and response.incomplete.
func TestResponsesStreamingProtocol(t *testing.T) {
	provider := &scriptedProvider{chunks: []service.StreamChunk{
		{ReasoningContent: "think"},
		{ReasoningContent: "ing"},
		{Content: "Hel"},
		{Content: "lo"},
		{ToolCalls: []service.ToolCall{{ID: "c1", Name: "lookup", Arguments: map[string]any{"q": "go"}}}},
		{ToolCalls: []service.ToolCall{{ID: "c2", Name: "apply_patch", Arguments: map[string]any{customToolInputKey: "PATCH"}}}},
		{FinishReason: "length", Usage: &service.Usage{PromptTokens: 5, CompletionTokens: 7}},
	}}
	s, p, ctx := anthropicEndpointServer(t, map[string]ProviderInfo{
		"oa": {provider: provider, providerType: "openai", defaultModel: "gpt", models: []string{"gpt"}},
	})
	token := gatewayRoutingToken(t, ctx, p, "at_responses_stream_t", service.APIToken{})

	r := httptest.NewRequest(http.MethodPost, "/at/gateway/v1/responses", strings.NewReader(`{
		"model":"oa/gpt","stream":true,"input":"hi",
		"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}},{"type":"custom","name":"apply_patch"}]
	}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	events := readResponsesSSE(t, w.Body.String())
	names := make([]string, 0, len(events))
	for i, event := range events {
		names = append(names, event.name)
		if event.data["type"] != event.name {
			t.Fatalf("event %d type %v != name %s", i, event.data["type"], event.name)
		}
		if seq, _ := event.data["sequence_number"].(float64); int(seq) != i {
			t.Fatalf("event %d (%s) sequence_number = %v", i, event.name, event.data["sequence_number"])
		}
	}
	want := []string{
		"response.created", "response.in_progress",
		"response.output_item.added", "response.reasoning_summary_part.added",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done", "response.reasoning_summary_part.done", "response.output_item.done",
		"response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.delta",
		"response.output_text.done", "response.content_part.done", "response.output_item.done",
		"response.output_item.added", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.output_item.done",
		"response.output_item.added", "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done", "response.output_item.done",
		"response.incomplete",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}

	final := events[len(events)-1].data["response"].(map[string]any)
	if final["status"] != "incomplete" || final["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Fatalf("final = %#v", final)
	}
	output := final["output"].([]any)
	types := []string{}
	for _, raw := range output {
		types = append(types, raw.(map[string]any)["type"].(string))
	}
	if strings.Join(types, ",") != "reasoning,message,function_call,custom_tool_call" {
		t.Fatalf("output types = %v", types)
	}
	if output[1].(map[string]any)["content"].([]any)[0].(map[string]any)["text"] != "Hello" ||
		output[2].(map[string]any)["arguments"] != `{"q":"go"}` || output[3].(map[string]any)["input"] != "PATCH" {
		t.Fatalf("output = %#v", output)
	}
	if usage := final["usage"].(map[string]any); usage["output_tokens"] != float64(7) {
		t.Fatalf("usage = %#v", usage)
	}
	// Custom tool reached the provider as a function taking one string.
	if len(provider.gotTools) != 2 || provider.gotTools[1].Name != "apply_patch" {
		t.Fatalf("provider tools = %+v", provider.gotTools)
	}
}

func TestGatewayGetModel(t *testing.T) {
	s, p, ctx := anthropicEndpointServer(t, map[string]ProviderInfo{
		"oa": {providerType: "openai", defaultModel: "gpt", models: []string{"gpt", "openai/gpt-x"}},
	})
	token := gatewayRoutingToken(t, ctx, p, "at_get_model_token_t", service.APIToken{})
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.server.ServeHTTP(w, r)
		return w
	}
	for _, id := range []string{"oa/gpt", "oa/openai/gpt-x"} {
		w := get("/at/gateway/v1/models/" + id)
		var model wire.ModelData
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &model) != nil || model.ID != id || model.Object != "model" {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
	}
	if w := get("/at/gateway/v1/models/oa/missing"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "model_not_found") {
		t.Fatalf("missing: %d %s", w.Code, w.Body)
	}
}
