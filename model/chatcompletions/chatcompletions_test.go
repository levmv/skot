package chatcompletions

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/model"
	"github.com/levmv/skot/model/transport"
)

func TestCompleteStreamsTextAndReasoning(t *testing.T) {
	var received struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Stream        bool `json:"stream"`
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("authorization = %q", request.Header.Get("Authorization"))
		}
		if request.Header.Get("X-Test") != "yes" {
			t.Errorf("X-Test = %q", request.Header.Get("X-Test"))
		}
		if err := json.UnmarshalRead(request.Body, &received); err != nil {
			t.Errorf("decode request: %v", err)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, ": keep-alive\r\n")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"checking \"},\"finish_reason\":null}]}\r\n\r\n")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hel\"},\"finish_reason\":null}]}\r\n\r\n")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\r\n\r\n")
		_, _ = io.WriteString(writer, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":5,\"total_tokens\":17,\"prompt_tokens_details\":{\"cached_tokens\":4},\"completion_tokens_details\":{\"reasoning_tokens\":3}}}\r\n\r\n")
		_, _ = io.WriteString(writer, "data: [DONE]\r\n\r\n")
	}))

	backend := newTestServerBackend(t, server, "/v1")
	var events []model.StreamEvent
	response, err := backend.Complete(context.Background(), model.Request{
		Instructions: "be brief",
		Items:        []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, func(event model.StreamEvent) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}

	if received.Model != "test-model" || !received.Stream {
		t.Fatalf("request model/stream = %q/%v", received.Model, received.Stream)
	}
	if received.StreamOptions == nil || !received.StreamOptions.IncludeUsage {
		t.Fatal("request does not ask for streaming usage")
	}
	if len(received.Messages) != 2 || received.Messages[0].Role != "system" || received.Messages[0].Content != "be brief" ||
		received.Messages[1].Role != "user" || received.Messages[1].Content != "hi" {
		t.Fatalf("messages = %#v", received.Messages)
	}
	if response.StopReason != "stop" {
		t.Fatalf("stop reason = %q", response.StopReason)
	}
	if response.Usage.Tokens.Known() != (model.TokenCounts{
		InputTokens: 12, CachedInputTokens: 4, OutputTokens: 5, ReasoningTokens: 3, TotalTokens: 17,
	}) {
		t.Fatalf("usage = %#v", response.Usage)
	}
	if got := response.Items; !reflect.DeepEqual(got, []model.Item{
		{Kind: model.ItemReasoning, Text: "checking "},
		{Kind: model.ItemAssistantText, Text: "hello"},
	}) {
		t.Fatalf("items = %#v", got)
	}
	if got := events; !reflect.DeepEqual(got, []model.StreamEvent{
		{Kind: model.EventReasoningSummaryDelta, Text: "checking "},
		{Kind: model.EventTextDelta, Text: "hel"},
		{Kind: model.EventTextDelta, Text: "lo"},
	}) {
		t.Fatalf("events = %#v", got)
	}
}

func TestStreamDeltaDecodesEitherReasoningField(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "standard", raw: `{"reasoning_content":"standard"}`, want: "standard"},
		{name: "alias", raw: `{"reasoning":"alias"}`, want: "alias"},
		{name: "standard wins", raw: `{"reasoning_content":"standard","reasoning":"alias"}`, want: "standard"},
		{name: "empty standard wins", raw: `{"reasoning_content":"","reasoning":"alias"}`, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var delta streamDelta
			if err := json.Unmarshal([]byte(test.raw), &delta); err != nil {
				t.Fatal(err)
			}
			if delta.reasoningText() != test.want {
				t.Fatalf("reasoning = %q", delta.reasoningText())
			}
		})
	}
}

func TestCompleteAccumulatesToolCallDeltas(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"provider_call_1\",\"type\":\"function\",\"function\":{\"name\":\"render\",\"arguments\":\"{\\\"mark\"}}]},\"finish_reason\":null}]}\n\n")
		// Some compatible providers omit index on later deltas.
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"up\\\":\\\"<p>&</p>\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	}))

	backend := newTestServerBackend(t, server, "")
	response, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "read it"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 1 || response.Items[0].ToolCall == nil {
		t.Fatalf("items = %#v", response.Items)
	}
	call := response.Items[0].ToolCall
	if call.Name != "render" || call.RawArguments != `{"markup":"<p>&</p>"}` {
		t.Fatalf("call = %#v", call)
	}
	if len(call.ProviderReferences) != 1 || call.ProviderReferences[0].Kind != "chat_completions.test.call_id" {
		t.Fatalf("provider references = %#v", call.ProviderReferences)
	}
	var providerID string
	if err := json.Unmarshal(call.ProviderReferences[0].Data, &providerID); err != nil || providerID != "provider_call_1" {
		t.Fatalf("provider call ID = %q, error = %v", providerID, err)
	}
}

func TestCompletePreservesPartialTextAtLocalOutputLimit(t *testing.T) {
	first := `{"choices":[{"index":0,"delta":{"content":"kept","tool_calls":[{"index":0,"id":"provider_call","type":"function","function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":null}]}`
	second := `{"choices":[{"index":0,"delta":{"content":"dropped"},"finish_reason":"stop"}]}`
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(writer, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", first, second)
	}))

	backend := newTestServerBackend(t, server, "")
	backend.maxCompletionBytes = len(first)
	var events []model.StreamEvent
	response, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "continue forever"}},
	}, func(event model.StreamEvent) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.StopReason != model.StopReasonOutputLimit {
		t.Fatalf("stop reason = %q", response.StopReason)
	}
	if got := response.Items; !reflect.DeepEqual(got, []model.Item{{Kind: model.ItemAssistantText, Text: "kept"}}) {
		t.Fatalf("partial items = %#v", got)
	}
	if got := events; !reflect.DeepEqual(got, []model.StreamEvent{{Kind: model.EventTextDelta, Text: "kept"}}) {
		t.Fatalf("stream events = %#v", got)
	}
}

func TestCompleteRejectsOversizedRequestWithoutSendingIt(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))

	backend := newTestServerBackend(t, server, "")
	backend.maxRequestBytes = 64
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: strings.Repeat("x", 128)}},
	}, nil)
	if !errors.Is(err, model.ErrInvalidRequest) || !errors.Is(err, model.ErrModelRequestTooLarge) {
		t.Fatalf("error = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("provider requests = %d, want 0", requests.Load())
	}
}

func TestBuildRequestMapsProductCallIDBackToProviderID(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	providerID := jsontext.Value(`"provider_call_7"`)
	request, err := backend.buildRequest(model.Request{
		ProviderEpoch: "epoch_1",
		Items: []model.Item{
			{Kind: model.ItemUserText, Text: "read it"},
			{Kind: model.ItemReasoning, ResponseID: "response_1", ProviderContext: &model.ProviderContext{Backend: "chat_completions.test", Epoch: "epoch_1"}, Text: "need the file"},
			{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{
				ID:           "call_local",
				Name:         "read_file",
				RawArguments: `{"path":"README.md"}`,
				ProviderReferences: []model.ProviderReference{{
					Kind:    "chat_completions.test.call_id",
					Backend: "chat_completions.test",
					Epoch:   "epoch_1",
					Data:    providerID,
				}},
			}},
			{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_local", Content: model.TextContent("contents")}},
		},
		Tools: []model.ToolSpec{{Name: "read_file", Description: "Read a file", InputSchema: jsontext.Value(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 3 {
		t.Fatalf("messages = %#v", request.Messages)
	}
	assistantMessage := request.Messages[1]
	if assistantMessage.ReasoningContent != "need the file" || len(assistantMessage.ToolCalls) != 1 {
		t.Fatalf("assistant message = %#v", assistantMessage)
	}
	if assistantMessage.ToolCalls[0].ID != "provider_call_7" {
		t.Fatalf("assistant tool call ID = %q", assistantMessage.ToolCalls[0].ID)
	}
	if request.Messages[2].ToolCallID != "provider_call_7" {
		t.Fatalf("tool result call ID = %q", request.Messages[2].ToolCallID)
	}
	if len(request.Tools) != 1 || string(request.Tools[0].Function.Parameters) != `{"type":"object"}` {
		t.Fatalf("tools = %#v", request.Tools)
	}
}

func TestBuildRequestGroupsImageToolResultsAfterAllToolMessages(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	request, err := backend.buildRequest(model.Request{Items: []model.Item{
		{Kind: model.ItemUserText, Text: "inspect both"},
		{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{ID: "call_1", Name: "read", RawArguments: `{"path":"one.png"}`}},
		{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{ID: "call_2", Name: "read", RawArguments: `{"path":"two.jpg"}`}},
		{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_1", Content: model.ImageToolContent("first", model.ImageContent{
			MediaType: "image/png", Data: []byte{1}, Width: 10, Height: 5,
		})}},
		{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_2", Content: model.ImageToolContent("second", model.ImageContent{
			MediaType: "image/jpeg", Data: []byte{2}, Width: 8, Height: 4,
		})}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 5 || request.Messages[2].Role != "tool" || request.Messages[2].Content.Text != "first" ||
		request.Messages[3].Role != "tool" || request.Messages[3].Content.Text != "second" || request.Messages[4].Role != "user" {
		t.Fatalf("messages = %#v", request.Messages)
	}
	parts := request.Messages[4].Content.Parts
	if len(parts) != 4 || parts[0].Type != "text" || parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,AQ==" ||
		parts[2].Type != "text" || parts[3].ImageURL == nil || parts[3].ImageURL.URL != "data:image/jpeg;base64,Ag==" {
		t.Fatalf("synthetic image message = %#v", parts)
	}
}

func TestBuildRequestMapsBoundaryEventToSystemMessage(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	request, err := backend.buildRequest(model.Request{Items: []model.Item{
		{Kind: model.ItemUserText, Text: "continue"},
		{Kind: model.ItemBoundaryText, Text: "Background job job-1 completed."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := request.Messages; !reflect.DeepEqual(got, []chatMessage{
		{Role: "user", Content: textChatContent("continue")},
		{Role: "system", Content: textChatContent("Background job job-1 completed.")},
	}) {
		t.Fatalf("messages = %#v", got)
	}
}

func TestBuildRequestStripsReasoningFromOlderTurns(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	request, err := backend.buildRequest(model.Request{Items: []model.Item{
		{Kind: model.ItemUserText, Text: "first"},
		{Kind: model.ItemReasoning, ResponseID: "response_1", Text: "old reasoning"},
		{Kind: model.ItemAssistantText, ResponseID: "response_1", Text: "first answer"},
		{Kind: model.ItemUserText, Text: "second"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 3 {
		t.Fatalf("messages = %#v", request.Messages)
	}
	if request.Messages[1].ReasoningContent != "" {
		t.Fatalf("old reasoning was sent: %#v", request.Messages[1])
	}
}

func TestBuildRequestKeepsDeepSeekReasoningFromAllTurns(t *testing.T) {
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "deepseek",
			Endpoint:   "http://example.invalid/v1/chat/completions",
			Authorizer: transport.BearerToken("unused"),
			APIModel:   "deepseek-flash",
		}),
		Traits: RouteTraits{
			ReasoningReplay: ReasoningReplayAllTurns,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	owned := &model.ProviderContext{Backend: "chat_completions.deepseek", Epoch: "epoch_deepseek"}
	items := []model.Item{
		{Kind: model.ItemUserText, Text: "first"},
		{Kind: model.ItemReasoning, ResponseID: "response_1", ProviderContext: owned, Text: "tool reasoning"},
		{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{
			ID: "call_1", Name: "read", RawArguments: `{"path":"README.md"}`,
		}},
		{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_1", Content: model.TextContent("contents")}},
		{Kind: model.ItemReasoning, ResponseID: "response_2", ProviderContext: owned, Text: "plain reasoning"},
		{Kind: model.ItemAssistantText, ResponseID: "response_2", Text: "done"},
		{Kind: model.ItemUserText, Text: "second"},
	}
	request, err := backend.buildRequest(model.Request{
		ProviderEpoch: "epoch_deepseek",
		Items:         items,
		Tools:         []model.ToolSpec{{Name: "read", InputSchema: jsontext.Value(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 5 {
		t.Fatalf("messages = %#v", request.Messages)
	}
	if request.Messages[1].ReasoningContent != "tool reasoning" || request.Messages[3].ReasoningContent != "plain reasoning" {
		t.Fatalf("deepseek reasoning projection = %#v", request.Messages)
	}
	if len(items) != 7 || items[4].Kind != model.ItemReasoning || items[4].Text != "plain reasoning" {
		t.Fatalf("caller items were mutated: %#v", items)
	}
}

func TestBuildRequestUsesSessionAsOpenAIPromptCacheKey(t *testing.T) {
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "openai",
			Endpoint:   "http://example.invalid/v1/chat/completions",
			Authorizer: transport.BearerToken("unused"),
			APIModel:   "gpt-test",
		}),
		Traits: RouteTraits{PromptCacheKey: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := backend.buildRequest(model.Request{
		SessionID: "session_stable",
		Items:     []model.Item{{Kind: model.ItemUserText, Text: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.PromptCacheKey != "session_stable" {
		t.Fatalf("prompt cache key = %q", request.PromptCacheKey)
	}
}

func TestBuildRequestDoesNotInferOptionalFieldsFromProviderName(t *testing.T) {
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "openai",
			Endpoint:   "http://example.invalid/v1/chat/completions",
			Authorizer: transport.BearerToken("unused"),
			APIModel:   "gpt-test",
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := backend.buildRequest(model.Request{
		SessionID: "session_stable", Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.PromptCacheKey != "" {
		t.Fatalf("undeclared prompt cache key = %q", request.PromptCacheKey)
	}
	if _, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "openrouter",
			Endpoint:   "http://example.invalid/v1/chat/completions",
			Authorizer: transport.BearerToken("unused"),
			APIModel:   "model",
		}),
		ReasoningEffort: "high"}); !errors.Is(err, model.ErrInvalidRequest) {
		t.Fatalf("undeclared reasoning effort error = %v", err)
	}
}

func TestBuildRequestMapsReasoningEffortByRouteTrait(t *testing.T) {
	for _, test := range []struct {
		name         string
		effort       string
		encoding     ReasoningEffortEncoding
		wantTopLevel string
		wantNested   string
		wantThinking string
	}{
		{name: "top-level", effort: "high", encoding: ReasoningEffortTopLevel, wantTopLevel: "high"},
		{name: "nested", effort: "high", encoding: ReasoningEffortNested, wantNested: "high"},
		{name: "thinking off", effort: "off", encoding: ReasoningEffortThinking, wantThinking: "disabled"},
		{name: "thinking high", effort: "high", encoding: ReasoningEffortThinking, wantTopLevel: "high", wantThinking: "enabled"},
		{name: "thinking max", effort: "max", encoding: ReasoningEffortThinking, wantTopLevel: "max", wantThinking: "enabled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend, err := New(Config{
				Connection: newTestConnection(t, transport.Config{
					API:        "chat_completions",
					Provider:   "test",
					Endpoint:   "http://example.invalid/v1/chat/completions",
					Authorizer: transport.BearerToken("unused"),
					APIModel:   "model",
				}),
				ReasoningEffort: " " + strings.ToUpper(test.effort) + " ", Traits: RouteTraits{ReasoningEffort: test.encoding}})
			if err != nil {
				t.Fatal(err)
			}
			request, err := backend.buildRequest(model.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if request.ReasoningEffort != test.wantTopLevel {
				t.Fatalf("top-level effort = %q", request.ReasoningEffort)
			}
			gotNested := ""
			if request.Reasoning != nil {
				gotNested = request.Reasoning.Effort
			}
			if gotNested != test.wantNested {
				t.Fatalf("nested effort = %q", gotNested)
			}
			gotThinking := ""
			if request.Thinking != nil {
				gotThinking = request.Thinking.Type
			}
			if gotThinking != test.wantThinking {
				t.Fatalf("thinking = %q", gotThinking)
			}
			if backend.reasoningEffort != test.effort {
				t.Fatalf("reasoning effort = %q", backend.reasoningEffort)
			}
		})
	}
}

func TestBuildRequestOmitsDefaultReasoningEffort(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	request, err := backend.buildRequest(model.Request{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "reasoning_effort") || strings.Contains(string(raw), `"reasoning"`) {
		t.Fatalf("default effort changed wire request: %s", raw)
	}
}

func TestBuildRequestUsesCanonicalAPIModel(t *testing.T) {
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API: "chat_completions", Provider: "openrouter", APIModel: "openrouter/free",
			Endpoint: "http://example.invalid/v1/chat/completions", Authorizer: transport.BearerToken("unused"),
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := backend.buildRequest(model.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if request.Model != "openrouter/free" {
		t.Fatalf("wire model = %q", request.Model)
	}
}

func TestBuildRequestPlacesSummaryBeforeVerbatimMessages(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	request, err := backend.buildRequest(model.Request{
		Instructions: "instructions",
		Summary:      "older work summary",
		Items:        []model.Item{{Kind: model.ItemUserText, Text: "recent question"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 3 || request.Messages[0].Content.Text != "instructions" ||
		request.Messages[1].Content.Text != "Conversation summary:\nolder work summary" || request.Messages[2].Content.Text != "recent question" {
		t.Fatalf("messages = %#v", request.Messages)
	}
}

func TestBuildRequestDropsMismatchedProviderMetadata(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	providerID := jsontext.Value(`"provider_call_old"`)
	request, err := backend.buildRequest(model.Request{
		ProviderEpoch: "epoch_new",
		Items: []model.Item{
			{Kind: model.ItemUserText, Text: "first"},
			{Kind: model.ItemReasoning, ResponseID: "response_1", ProviderContext: &model.ProviderContext{Backend: "chat_completions.test", Epoch: "epoch_old"}, Text: "old reasoning"},
			{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{
				ID: "call_local", Name: "read", RawArguments: `{}`,
				ProviderReferences: []model.ProviderReference{{
					Kind: "chat_completions.test.call_id", Backend: "chat_completions.test", Epoch: "epoch_old", Data: providerID,
				}},
			}},
			{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_local", Content: model.TextContent("done")}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.Messages[1].ReasoningContent != "" || request.Messages[1].ToolCalls[0].ID != "call_local" || request.Messages[2].ToolCallID != "call_local" {
		t.Fatalf("mismatched provider metadata leaked: %#v", request.Messages)
	}
}

func TestCompleteReturnsProviderHTTPError(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Retry-After", "7")
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(writer, `{"error":{"message":"slow down","type":"rate_limit"}}`)
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("error = %v", err)
	}
	if !errors.Is(err, model.ErrProviderFailure) {
		t.Fatalf("429 class = %v", err)
	}
	var providerErr *model.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != model.ProviderErrorRateLimit ||
		providerErr.Code != "" || providerErr.Type != "rate_limit" || !providerErr.Retryable || providerErr.RetryAfter != 7*time.Second {
		t.Fatalf("429 provider metadata = %#v", providerErr)
	}
}

func TestCompleteClassifiesDeepSeekQuotaCodeBeforeHTTP429(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(writer, `{"error":{"message":"billing detail","type":"rate_limit_error","code":"insufficient_quota"}}`)
	}))
	client := server.Client()

	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "deepseek",
			Endpoint:   server.URL + "/chat/completions",
			HTTPClient: client,
			Authorizer: transport.BearerToken("secret"),
			APIModel:   "deepseek-v4-flash",
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	var providerErr *model.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != model.ProviderErrorQuota || providerErr.Retryable ||
		providerErr.Code != "insufficient_quota" || providerErr.Type != "rate_limit_error" {
		t.Fatalf("quota provider metadata = %#v (%v)", providerErr, err)
	}
}

func TestCompleteClassifiesPaymentRequiredAsNonRetryableProviderFailure(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(writer, `{"error":{"message":"more credits required"}}`)
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}}}, nil)
	var providerErr *model.ProviderError
	if !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, model.ErrInvalidRequest) ||
		!errors.As(err, &providerErr) || providerErr.Kind != model.ProviderErrorQuota || providerErr.Retryable {
		t.Fatalf("402 class/metadata = %v / %#v", err, providerErr)
	}
}

func TestCompleteClassifiesStructuredStreamContextLimit(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"error\":{\"message\":\"opaque detail\",\"type\":\"invalid_request_error\",\"code\":400,\"metadata\":{\"error_type\":\"request_too_large\"}}}\n\n")
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	var providerErr *model.ProviderError
	if !errors.Is(err, model.ErrModelRequestTooLarge) || !errors.As(err, &providerErr) ||
		providerErr.Kind != model.ProviderErrorRequestTooLarge || providerErr.Type != "request_too_large" ||
		providerErr.StatusCode != 0 || providerErr.Retryable || strings.Contains(err.Error(), "HTTP 0") {
		t.Fatalf("error/metadata = %v / %#v", err, providerErr)
	}
}

func TestCompleteTimesOutIdleStream(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		writer.(http.Flusher).Flush()
		<-request.Context().Done()
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}}, StreamIdleTimeout: 20 * time.Millisecond,
	}, nil)
	if !errors.Is(err, model.ErrModelStreamIdle) || !errors.Is(err, model.ErrProviderFailure) {
		t.Fatalf("idle stream error = %v", err)
	}
}

// Gateways such as OpenRouter answer a slow model with comment keep-alives
// only. They are stream activity, so the idle deadline must not fire while
// they arrive.
func TestCompleteKeepsStreamAliveThroughComments(t *testing.T) {
	synctest.Test(t, testCompleteKeepsStreamAliveThroughComments)
}

func TestCompleteWaitsForChoiceZeroBeforeDraining(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(writer, `data: {"choices":[{"index":1,"finish_reason":"stop"}]}`+"\n\n: ping\n: ping\n\n")
			writer.(http.Flusher).Flush()
			synctest.Sleep(6 * time.Second)
			_, _ = io.WriteString(writer, `data: {"choices":[{"index":0,"delta":{"content":"answer"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		}))
		response, err := newTestServerBackend(t, server, "").Complete(t.Context(), model.Request{
			Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
		}, nil)
		if err != nil || len(response.Items) != 1 || response.Items[0].Text != "answer" || response.StopReason != "stop" {
			t.Fatalf("completion = %#v, %v", response, err)
		}
	})
}

func testCompleteKeepsStreamAliveThroughComments(t *testing.T) {
	interval := 10 * time.Millisecond
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		flusher := writer.(http.Flusher)
		flusher.Flush()
		for range 6 {
			select {
			case <-time.After(interval):
			case <-request.Context().Done():
				return
			}
			_, _ = io.WriteString(writer, ": OPENROUTER PROCESSING\n\n")
			flusher.Flush()
		}
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
		flusher.Flush()
	}))

	backend := newTestServerBackend(t, server, "")
	response, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}}, StreamIdleTimeout: 3 * interval,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 1 || response.Items[0].Text != "hi" || response.StopReason != "stop" {
		t.Fatalf("response = %#v", response)
	}
}

func TestCompleteClassifiesBadRequestAsNonRetryableProviderFailure(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(writer, `{"error":{"message":"invalid messages"}}`)
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	var providerErr *model.ProviderError
	if !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, model.ErrInvalidRequest) || !errors.As(err, &providerErr) || providerErr.Retryable {
		t.Fatalf("400 class/metadata = %v / %#v", err, providerErr)
	}
}

func newTestBackend(t *testing.T, baseURL string) *Backend {
	return newTestBackendWithClient(t, baseURL, nil)
}

func newTestBackendWithClient(t *testing.T, baseURL string, client *http.Client) *Backend {
	t.Helper()
	header := make(http.Header)
	header.Set("X-Test", "yes")
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "test",
			Endpoint:   baseURL + "/chat/completions",
			HTTPClient: client,
			Authorizer: transport.BearerToken("secret"),
			Header:     header,
			APIModel:   "test-model",
		}),
		Traits: RouteTraits{
			ReasoningEffort: ReasoningEffortTopLevel,
			ReasoningReplay: ReasoningReplayCurrentTurn,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

func newTestServerBackend(t *testing.T, server *httptest.Server, path string) *Backend {
	t.Helper()
	client := server.Client()
	return newTestBackendWithClient(t, server.URL+path, client)
}

func projectionTestBackend(t *testing.T, policy ReasoningReplayPolicy) *Backend {
	t.Helper()
	backend, err := New(Config{
		Connection: newTestConnection(t, transport.Config{
			API:        "chat_completions",
			Provider:   "deepseek",
			Endpoint:   "http://example.invalid/v1/chat/completions",
			Authorizer: transport.BearerToken("unused"),
			APIModel:   "deepseek-v4-flash",
		}),
		Traits: RouteTraits{ReasoningReplay: policy},
	})
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

func projectionTestHistory() []model.Item {
	owned := &model.ProviderContext{Backend: "chat_completions.deepseek", Epoch: "epoch_deepseek"}
	return []model.Item{
		{Kind: model.ItemUserText, Text: "first"},
		{Kind: model.ItemReasoning, ResponseID: "response_1", ProviderContext: owned, Text: "tool thinking"},
		{Kind: model.ItemToolCall, ResponseID: "response_1", ToolCall: &model.ToolCall{ID: "call_1", Name: "read", RawArguments: `{}`}},
		{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call_1", Content: model.TextContent("contents")}},
		{Kind: model.ItemReasoning, ResponseID: "response_2", ProviderContext: owned, Text: "plain thinking"},
		{Kind: model.ItemAssistantText, ResponseID: "response_2", Text: "done"},
		{Kind: model.ItemUserText, Text: "second"},
		{Kind: model.ItemReasoning, ResponseID: "response_3", ProviderContext: owned, Text: "current thinking"},
		{Kind: model.ItemAssistantText, ResponseID: "response_3", Text: "answer"},
	}
}

func TestProjectModelItemsAppliesRouteReplayPolicy(t *testing.T) {
	tests := []struct {
		name   string
		policy ReasoningReplayPolicy
		want   []string
	}{
		{name: "all turns keep all reasoning", policy: ReasoningReplayAllTurns, want: []string{"tool thinking", "plain thinking", "current thinking"}},
		{name: "current turn keeps reasoning after the last user message", policy: ReasoningReplayCurrentTurn, want: []string{"current thinking"}},
		{name: "zero policy replays no reasoning", policy: "", want: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			history := projectionTestHistory()
			projected := projectionTestBackend(t, test.policy).ProjectModelItems(append([]model.Item(nil), history...))
			var got []string
			for _, item := range projected {
				if item.Kind == model.ItemReasoning {
					got = append(got, item.Text)
				}
			}
			if len(got) != len(test.want) {
				t.Fatalf("replayed reasoning = %q, want %q", got, test.want)
			}
			for index := range got {
				if got[index] != test.want[index] {
					t.Fatalf("replayed reasoning = %q, want %q", got, test.want)
				}
			}
			if len(projected) != len(history)-(3-len(test.want)) {
				t.Fatalf("projected %d of %d items", len(projected), len(history))
			}
		})
	}
}

func TestProviderStateContractVersionsEachReplayPolicy(t *testing.T) {
	tests := []struct {
		policy ReasoningReplayPolicy
		want   model.ProviderStateContract
	}{
		{policy: ReasoningReplayAllTurns, want: "chat_completions.reasoning_replay.all_turns.v1"},
		{policy: ReasoningReplayCurrentTurn, want: "chat_completions.reasoning_replay.current_turn.v1"},
		{policy: "", want: ""},
	}
	for _, test := range tests {
		if got := (RouteTraits{ReasoningReplay: test.policy}).ProviderStateContract(); got != test.want {
			t.Fatalf("contract for %q = %q, want %q", test.policy, got, test.want)
		}
	}
}

// Failed generations must discard buffered output and tool calls. A structured
// provider error takes precedence over the generic error finish reason.
func TestCompleteRejectsFailedGenerations(t *testing.T) {
	for _, test := range []struct {
		name, terminal, wantText string
		profile                  model.ResponseProfile
		wantKind                 model.ProviderErrorKind
		wantRetryable            bool
	}{
		{
			name:     "error finish reason",
			terminal: `{"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			wantText: `finish_reason "error"`, wantRetryable: true,
		},
		{
			name:     "native finish reason",
			terminal: `{"choices":[{"index":0,"delta":{},"finish_reason":"error","native_finish_reason":"MALFORMED_FUNCTION_CALL"}]}`,
			wantText: "MALFORMED_FUNCTION_CALL", wantRetryable: true,
		},
		{
			name:     "top-level provider error",
			terminal: `{"error":{"code":"server_error","message":"Provider disconnected unexpectedly"},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			wantText: "Provider disconnected unexpectedly", wantRetryable: true,
		},
		{
			name:     "choice provider error",
			terminal: `{"choices":[{"index":0,"delta":{},"finish_reason":"error","error":{"code":"server_error","message":"Provider disconnected unexpectedly"}}]}`,
			wantText: "Provider disconnected unexpectedly", wantRetryable: true,
		},
		{
			name:     "choice invalid request",
			terminal: `{"choices":[{"index":0,"delta":{},"finish_reason":"error","error":{"type":"invalid_request_error","message":"Invalid messages"}}]}`,
			wantText: "Invalid messages", wantKind: model.ProviderErrorRequest,
		},
		{
			name:     "provider overload code",
			terminal: `{"error":{"code":"provider_overloaded","message":"Upstream detail"}}`,
			wantText: "Upstream detail", wantKind: model.ProviderErrorUnavailable, wantRetryable: true,
		},
		{
			name:     "provider overload in metadata",
			terminal: `{"error":{"code":503,"message":"Upstream detail","metadata":{"error_type":"provider_overloaded"}}}`,
			wantText: "Upstream detail", wantKind: model.ProviderErrorUnavailable, wantRetryable: true,
		},
		{
			name:     "numeric request error",
			profile:  model.ResponseProfileOpenRouter,
			terminal: `{"error":{"code":400,"message":"Invalid messages","metadata":{"error_type":"invalid_prompt"}},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			wantText: "Invalid messages", wantKind: model.ProviderErrorRequest,
		},
		{
			name:     "numeric quota error",
			profile:  model.ResponseProfileOpenRouter,
			terminal: `{"error":{"code":402,"message":"Insufficient credits","metadata":{"error_type":"payment_required"}},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			wantText: "Insufficient credits", wantKind: model.ProviderErrorQuota,
		},
		{
			name:     "numeric rate limit",
			profile:  model.ResponseProfileOpenRouter,
			terminal: `{"error":{"code":429,"message":"Too many requests"},"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
			wantText: "Too many requests", wantKind: model.ProviderErrorRateLimit, wantRetryable: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(writer, `data: {"choices":[{"index":0,"delta":{"content":"partial","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"file\"}"}}]}}]}

`)
				fmt.Fprintf(writer, "data: %s\n\ndata: [DONE]\n\n", test.terminal)
			}))
			backend, err := New(Config{
				Connection: newTestConnection(t, transport.Config{
					API:             "chat_completions",
					Provider:        "gateway",
					ResponseProfile: test.profile,
					Endpoint:        server.URL + "/chat/completions",
					HTTPClient:      server.Client(),
					Authorizer:      transport.BearerToken("secret"),
					APIModel:        "google/gemini-3.8-flash",
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			response, err := backend.Complete(t.Context(), model.Request{
				Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
			}, nil)
			var providerErr *model.ProviderError
			if !errors.Is(err, model.ErrProviderFailure) || !errors.As(err, &providerErr) ||
				providerErr.Kind != test.wantKind || providerErr.Retryable != test.wantRetryable {
				t.Fatalf("error/metadata = %v / %#v", err, providerErr)
			}
			if !strings.Contains(err.Error(), test.wantText) || strings.Contains(err.Error(), "unsupported completion reason") {
				t.Fatalf("error = %v, want %q", err, test.wantText)
			}
			if providerErr.StatusCode != 0 || strings.Contains(err.Error(), "HTTP ") {
				t.Fatalf("in-band error reported an HTTP failure: %v / %#v", err, providerErr)
			}
			if len(response.Items) != 0 || response.StopReason != "" {
				t.Fatalf("failed generation returned a usable response: %#v", response)
			}
		})
	}
}

// An uninterpretable completion reason must not pass for a finished answer. A
// retry would only fetch the same uninterpretable value.
func TestCompleteRejectsUnknownFinishReason(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"guardrail_intervened\"}]}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	}))

	backend := newTestServerBackend(t, server, "")
	_, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	var providerErr *model.ProviderError
	if !errors.Is(err, model.ErrProviderFailure) || !errors.As(err, &providerErr) || providerErr.Retryable {
		t.Fatalf("unknown finish reason error = %v / %#v", err, providerErr)
	}
	if !strings.Contains(err.Error(), "guardrail_intervened") {
		t.Fatalf("error does not name the reason: %v", err)
	}
}

func TestCompleteNormalizesDoneOnlyTerminalToStop(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"done\"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	}))

	backend := newTestServerBackend(t, server, "")
	response, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StopReason != "stop" || len(response.Items) != 1 || response.Items[0].Text != "done" {
		t.Fatalf("response = %#v", response)
	}
}

func TestNormalizeFinishReasonCollapsesKnownSynonyms(t *testing.T) {
	backend := newTestBackend(t, "http://example.invalid/v1")
	tests := []struct{ raw, want string }{
		{raw: "stop", want: "stop"},
		{raw: "end_turn", want: "stop"},
		{raw: "TOOL_CALLS", want: "tool_calls"},
		{raw: "function_call", want: "tool_calls"},
		{raw: "length", want: "length"},
		{raw: "insufficient_system_resource", want: "insufficient_system_resource"},
	}
	for _, test := range tests {
		got, err := backend.normalizeFinishReason(test.raw)
		if err != nil || got != test.want {
			t.Fatalf("normalize(%q) = %q, %v; want %q", test.raw, got, err, test.want)
		}
	}
}

func TestNormalizedFinishReasonsHaveExpectedCompletionClassification(t *testing.T) {
	for provider, normalized := range finishReasons {
		wantIncomplete := normalized != "stop" && normalized != "tool_calls"
		if got := model.IsIncompleteStopReason(normalized); got != wantIncomplete {
			t.Errorf("finish reason %q normalized to %q: incomplete = %v, want %v", provider, normalized, got, wantIncomplete)
		}
	}
}

// A filtered or interrupted answer legitimately carries no content. Rejecting
// it would turn a deliberate incomplete result into a retried request failure.
func TestCompleteAcceptsEmptyIncompleteResponses(t *testing.T) {
	for _, reason := range []string{"content_filter", "insufficient_system_resource", "length"} {
		t.Run(reason, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\n", reason)
				_, _ = io.WriteString(writer, "data: [DONE]\n\n")
			}))

			backend := newTestServerBackend(t, server, "")
			response, err := backend.Complete(context.Background(), model.Request{
				Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
			}, nil)
			if err != nil {
				t.Fatalf("empty %s response = %v", reason, err)
			}
			if len(response.Items) != 0 || response.StopReason != reason {
				t.Fatalf("response = %#v", response)
			}
			if !model.IsIncompleteStopReason(response.StopReason) {
				t.Fatalf("%q is not an incomplete stop reason", response.StopReason)
			}
		})
	}
}

func TestCompletePreservesPartialOutputWithoutToolCalls(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		wantError    bool
	}{
		{name: "token limit", reason: "length"},
		{name: "content filter", reason: "content_filter"},
		{name: "malformed completed call", reason: "tool_calls", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				// A complete call followed by a truncated one.
				io.WriteString(writer, `data: {"choices":[{"index":0,"delta":{"content":"partial","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"first\"}"}},{"index":1,"id":"call_2","type":"function","function":{"name":"read","arguments":"{\"path\":\"unfinished"}}]}}]}

`)
				fmt.Fprintf(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\ndata: [DONE]\n\n", test.reason)
			}))
			backend := newTestServerBackend(t, server, "")
			response, err := backend.Complete(context.Background(), model.Request{}, nil)
			if test.wantError {
				if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
					t.Fatalf("malformed completed call error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(response.Items, []model.Item{{Kind: model.ItemAssistantText, Text: "partial"}}) ||
				response.StopReason != test.reason || response.Usage.Tokens.Known() != (model.TokenCounts{InputTokens: 10, OutputTokens: 3, TotalTokens: 13}) {
				t.Fatalf("incomplete response = %#v", response)
			}
		})
	}
}

func TestCompleteRejectsEmptyFinishedResponse(t *testing.T) {
	tests := []struct {
		name, delta, want string
	}{
		{name: "no items", delta: `{}`, want: "no output items"},
		{name: "reasoning only", delta: `{"reasoning_content":"thinking"}`, want: "without text or tool calls"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(writer, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":\"stop\"}]}\n\n", test.delta)
				_, _ = io.WriteString(writer, "data: [DONE]\n\n")
			}))

			backend := newTestServerBackend(t, server, "")
			_, err := backend.Complete(context.Background(), model.Request{
				Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
			}, nil)
			var providerErr *model.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Retryable || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("empty finished response error = %v (%#v), want non-retryable ProviderError containing %q", err, providerErr, test.want)
			}
		})
	}
}

func TestCompleteStreamsRefusalDelta(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"I cannot help \"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(writer, "data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"with that.\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(writer, "data: [DONE]\n\n")
	}))
	backend := newTestServerBackend(t, server, "")
	var streamed strings.Builder
	response, err := backend.Complete(context.Background(), model.Request{
		Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
	}, func(event model.StreamEvent) {
		if event.Kind == model.EventTextDelta {
			streamed.WriteString(event.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "I cannot help with that." {
		t.Fatalf("streamed refusal = %q", streamed.String())
	}
	want := []model.Item{{Kind: model.ItemAssistantText, Text: "I cannot help with that."}}
	if !reflect.DeepEqual(response.Items, want) || response.StopReason != "stop" {
		t.Fatalf("response = %#v", response)
	}
}

func TestCompleteRejectsConflictingToolCallIndexAndID(t *testing.T) {
	tests := []struct {
		name   string
		chunks string
		want   string
	}{
		{
			name: "conflicting IDs on same index",
			chunks: "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n" +
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_2\",\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: "conflicting IDs",
		},
		{
			name: "same ID across different indices",
			chunks: "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n" +
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n" +
				"data: [DONE]\n\n",
			want: "appeared at both index",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTestServer(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(writer, test.chunks)
			}))
			backend := newTestServerBackend(t, server, "")
			_, err := backend.Complete(context.Background(), model.Request{
				Items: []model.Item{{Kind: model.ItemUserText, Text: "hi"}},
			}, nil)
			var providerErr *model.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Retryable || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v (%#v), want non-retryable ProviderError containing %q", err, providerErr, test.want)
			}
		})
	}
}

func newTestConnection(t *testing.T, config transport.Config) *transport.Connection {
	t.Helper()
	connection, err := transport.New(config)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}
