package google_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/levmv/skot/model"
	"github.com/levmv/skot/model/google"
	"github.com/levmv/skot/model/transport"
)

func TestCompletionRules(t *testing.T) {
	for _, test := range []struct {
		name, body, stop, text string
		fail                   bool
	}{
		{name: "truncated", body: `{"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}`, fail: true},
		{name: "unknown finish", body: `{"candidates":[{"finishReason":"FUTURE_STOP"}]}`, fail: true},
		{name: "blocked", body: `{"promptFeedback":{"blockReason":"SAFETY"}}`, stop: "content_filter"},
		{name: "length", body: `{"candidates":[{"content":{"parts":[{"text":"partial"},{"functionCall":{"name":"lookup","args":{"x":1}}}]},"finishReason":"MAX_TOKENS"}]}`, stop: "max_tokens", text: "partial"},
		{name: "continuation", body: `{"candidates":[{"content":{"parts":[{"text":"partial"},{"functionCall":{"name":"lookup"}}]},"finishReason":"CONTINUATION","continuationToken":"opaque"}]}`, stop: "incomplete", text: "partial"},
		{name: "unsupported output", body: `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AQ=="}}]},"finishReason":"STOP"}]}`, fail: true},
		{name: "unrecognized content", body: `{"candidates":[{"content":{"parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/image"}}]},"finishReason":"STOP"}]}`, fail: true},
		{name: "multiple candidates", body: `{"candidates":[{"index":0,"finishReason":"STOP"},{"index":1,"finishReason":"STOP"}]}`, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return googleResponse("data: " + test.body + "\n\n"), nil
			})})
			response, err := backend.Complete(t.Context(), model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}}}, nil)
			if (err != nil) != test.fail || (!test.fail && response.StopReason != test.stop) {
				t.Fatalf("response=%+v error=%v", response, err)
			}
			var text string
			for _, item := range response.Items {
				if item.Kind != model.ItemAssistantText {
					t.Fatalf("unexpected partial item: %+v", item)
				}
				text += item.Text
			}
			if text != test.text {
				t.Fatalf("text=%q, want %q", text, test.text)
			}
		})
	}
}

func TestGenerationFailures(t *testing.T) {
	for _, test := range []struct {
		reason string
		retry  bool
		kind   model.ProviderErrorKind
	}{
		{reason: "MALFORMED_FUNCTION_CALL", retry: true},
		{reason: "UNEXPECTED_TOOL_CALL", retry: true},
		{reason: "MALFORMED_RESPONSE", retry: true},
		{reason: "MISSING_THOUGHT_SIGNATURE", kind: model.ProviderErrorRequest},
	} {
		t.Run(test.reason, func(t *testing.T) {
			backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return googleResponse(fmt.Sprintf("data: {\"candidates\":[{\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"lookup\",\"args\":{}}}]},\"finishReason\":%q}]}\n\ndata: {\"usageMetadata\":{\"promptTokenCount\":10,\"thoughtsTokenCount\":5}}\n\n", test.reason)), nil
			})})
			response, err := backend.Complete(t.Context(), model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}}}, nil)
			var providerErr *model.ProviderError
			if !errors.As(err, &providerErr) || !errors.Is(err, model.ErrProviderFailure) || providerErr.Code != test.reason || providerErr.Retryable != test.retry || providerErr.Kind != test.kind {
				t.Fatalf("error=%v metadata=%+v", err, providerErr)
			}
			if len(response.Items) != 0 || response.Usage.Status != model.UsageFinal || response.Usage.Tokens.Known().TotalTokens != 15 {
				t.Fatalf("failed generation returned calls or lost late usage: %+v", response)
			}
		})
	}
}

func TestStreamingSeparatesThoughtsAndRetainsTrailingUsage(t *testing.T) {
	backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return googleResponse(`data: {"candidates":[{"content":{"parts":[{"thought":true,"text":"Thinking"}]}}]}

data: {"candidates":[{"content":{"parts":[{"text":"Done"}]},"finishReason":"STOP"}]}

data: {"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":3}}

`), nil
	})})
	var text, thoughts string
	response, err := backend.Complete(t.Context(), model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}}}, func(event model.StreamEvent) {
		switch event.Kind {
		case model.EventTextDelta:
			text += event.Text
		case model.EventReasoningSummaryDelta:
			thoughts += event.Text
		}
	})
	if err != nil || text != "Done" || thoughts != "Thinking" {
		t.Fatalf("text=%q thoughts=%q error=%v", text, thoughts, err)
	}
	if response.Usage.Status != model.UsageFinal || response.Usage.Tokens.Known().TotalTokens != 15 {
		t.Fatalf("lost usage after STOP: %+v", response.Usage)
	}
}

func TestDefaultThinkingLevel(t *testing.T) {
	backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body struct {
			Config struct {
				Thinking struct {
					Level   *string `json:"thinkingLevel"`
					Include bool    `json:"includeThoughts"`
				} `json:"thinkingConfig"`
			} `json:"generationConfig"`
		}
		if err := json.UnmarshalRead(request.Body, &body); err != nil {
			t.Fatal(err)
		}
		if !body.Config.Thinking.Include || body.Config.Thinking.Level != nil {
			t.Fatalf("default thinking config=%+v", body.Config.Thinking)
		}
		return googleResponse("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Done\"}]},\"finishReason\":\"STOP\"}]}\n\n"), nil
	})})
	if _, err := backend.Complete(t.Context(), model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}}}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestImagesAndFunctionResults(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body struct {
			Contents []struct {
				Role  string                      `json:"role"`
				Parts []map[string]jsontext.Value `json:"parts"`
			} `json:"contents"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Contents) != 3 || len(body.Contents[0].Parts) != 2 {
			t.Fatalf("contents=%+v", body.Contents)
		}
		var tool struct {
			Name     string                      `json:"name"`
			Response map[string]string           `json:"response"`
			Parts    []map[string]jsontext.Value `json:"parts"`
		}
		if err := json.Unmarshal(body.Contents[2].Parts[0]["functionResponse"], &tool); err != nil || tool.Name != "screenshot" || tool.Response["output"] != "captured" || len(tool.Parts) != 1 {
			t.Fatalf("function response=%+v error=%v", tool, err)
		}
		for source, raw := range map[string]jsontext.Value{
			"user":        body.Contents[0].Parts[1]["inlineData"],
			"tool result": tool.Parts[0]["inlineData"],
		} {
			var image struct {
				MIMEType string `json:"mimeType"`
				Data     []byte `json:"data"`
			}
			if err := json.Unmarshal(raw, &image); err != nil || image.MIMEType != "image/png" || string(image.Data) != "image-fixture" {
				t.Fatalf("%s image=%+v error=%v", source, image, err)
			}
		}
		return googleResponse("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Done\"}]},\"finishReason\":\"STOP\"}]}\n\n"), nil
	})}
	backend := newBackend(t, client)
	image := model.ImageContent{MediaType: "image/png", Data: []byte("image-fixture"), Width: 1, Height: 1}
	request := model.Request{Items: []model.Item{
		{Kind: model.ItemUserText, Content: model.ImageToolContent("look", image)},
		{Kind: model.ItemToolCall, ResponseID: "response", ToolCall: &model.ToolCall{ID: "local-call", Name: "screenshot", RawArguments: "{}"}},
		{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "local-call", Content: model.ImageToolContent("captured", image)}},
	}}
	if _, err := backend.Complete(t.Context(), request, nil); err != nil {
		t.Fatal(err)
	}
}

func TestToolResultsKeepFollowingInputInSeparateTurn(t *testing.T) {
	for _, kind := range []model.ItemKind{model.ItemUserText, model.ItemBoundaryText} {
		t.Run(string(kind), func(t *testing.T) {
			backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				var body struct {
					Contents []struct {
						Role  string `json:"role"`
						Parts []struct {
							Text     string `json:"text"`
							Response *struct {
								Name     string            `json:"name"`
								Response map[string]string `json:"response"`
							} `json:"functionResponse"`
						} `json:"parts"`
					} `json:"contents"`
				}
				if err := json.UnmarshalRead(request.Body, &body); err != nil {
					t.Fatal(err)
				}
				if len(body.Contents) != 4 {
					t.Fatalf("tool results and following input must have separate turns: %+v", body.Contents)
				}
				results, input := body.Contents[2], body.Contents[3]
				if results.Role != "user" || len(results.Parts) != 2 || input.Role != "user" || len(input.Parts) != 1 || input.Parts[0].Text != "continue" {
					t.Fatalf("lost parallel results or following input: %+v", body.Contents)
				}
				for i, part := range results.Parts {
					if part.Response == nil || part.Response.Name != "lookup" || part.Response.Response["output"] != fmt.Sprintf("result-%d", i) {
						t.Fatalf("result %d = %+v", i, part)
					}
				}
				return googleResponse("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Done\"}]},\"finishReason\":\"STOP\"}]}\n\n"), nil
			})})
			request := model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "look up both"}}}
			for i := range 2 {
				request.Items = append(request.Items, model.Item{Kind: model.ItemToolCall, ResponseID: "response", ToolCall: &model.ToolCall{
					ID: fmt.Sprintf("call-%d", i), Name: "lookup", RawArguments: "{}",
				}})
			}
			for i := range 2 {
				request.Items = append(request.Items, model.Item{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{
					CallID: fmt.Sprintf("call-%d", i), Content: model.TextContent(fmt.Sprintf("result-%d", i)),
				}})
			}
			request.Items = append(request.Items, model.Item{Kind: kind, Text: "continue"})
			if _, err := backend.Complete(t.Context(), request, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func newBackend(t *testing.T, client *http.Client) *google.Backend {
	t.Helper()
	connection, err := transport.New(transport.Config{API: "gemini", Provider: "google", APIModel: "test-model", Endpoint: "https://example.test/models/test-model:streamGenerateContent", HTTPClient: client, Authorizer: transport.BearerToken("unused")})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := google.New(google.Config{Connection: connection})
	if err != nil {
		t.Fatal(err)
	}
	return backend
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func googleResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestOpaqueReasoningEstimateFollowsSignedParts(t *testing.T) {
	const id = "response"
	items := []model.Item{
		{Kind: model.ItemReasoning, ResponseID: id, ProviderData: []model.ProviderData{{
			Kind: "gemini.parts.v1",
			Data: jsontext.Value(`[
				{"thought":true,"text":"checking ","thoughtSignature":"abc"},
				{"thought":true,"text":"options","thoughtSignature":"de"},
				{"text":"done","thoughtSignature":"vwxyz"}
			]`),
		}}},
		{Kind: model.ItemReasoning, ResponseID: id, Text: "checking options"},
		{Kind: model.ItemAssistantText, ResponseID: id, Text: "done"},
	}

	projected := google.ProjectModelItems(slices.Clone(items))
	sizes := make([]int, len(projected))
	google.OpaqueReasoningBytes(projected, sizes)
	if want := []int{5, 5, 0}; !slices.Equal(sizes, want) {
		t.Fatalf("signature bytes = %v, want %v", sizes, want)
	}

	items[2].Text = "edited"
	projected = google.ProjectModelItems(items)
	if len(projected) != 1 || projected[0].Kind != model.ItemAssistantText || projected[0].Text != "edited" {
		t.Fatalf("projection after edit = %+v", projected)
	}
}

func TestSignedPartsOmitUnsignedEmptyText(t *testing.T) {
	for _, test := range []struct {
		name     string
		stream   string
		stop     string
		wantPart []map[string]any
	}{
		{
			name: "tool call stream",
			stream: strings.Join([]string{
				`data: {"candidates":[{"content":{"parts":[{"text":"Checking"}]}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"native-call","name":"lookup","args":{"q":"x"}},"thoughtSignature":"call-sig"}]}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"thought":true,"text":""},{"text":""}]},"finishReason":"STOP"}]}`,
			}, "\n\n") + "\n\n",
			stop: "tool_calls",
			wantPart: []map[string]any{
				{"text": "Checking"},
				{"functionCall": map[string]any{"id": "native-call", "name": "lookup", "args": map[string]any{"q": "x"}}, "thoughtSignature": "call-sig"},
			},
		},
		{
			name: "signed empty text and metadata preserved",
			stream: strings.Join([]string{
				`data: {"candidates":[{"content":{"parts":[{"text":"Hello"}]}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"text":"","futureMetadata":{"tag":"opaque"}},{"text":"","thoughtSignature":"empty-sig"},{"text":""}]},"finishReason":"STOP"}]}`,
			}, "\n\n") + "\n\n",
			stop: "stop",
			wantPart: []map[string]any{
				{"text": "Hello"},
				{"text": "", "futureMetadata": map[string]any{"tag": "opaque"}},
				{"text": "", "thoughtSignature": "empty-sig"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			var replayed []map[string]any
			backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					return googleResponse(test.stream), nil
				}
				var body struct {
					Contents []struct {
						Role  string           `json:"role"`
						Parts []map[string]any `json:"parts"`
					} `json:"contents"`
				}
				if err := json.UnmarshalRead(request.Body, &body); err != nil {
					t.Fatal(err)
				}
				if len(body.Contents) < 2 || body.Contents[1].Role != "model" {
					t.Fatalf("unexpected step 2 contents: %+v", body.Contents)
				}
				replayed = body.Contents[1].Parts
				return googleResponse(`data: {"candidates":[{"content":{"parts":[{"text":"Done"}]},"finishReason":"STOP"}]}` + "\n\n"), nil
			})})

			replay, err := (model.ReplayContext{}).ForModel(model.Info{
				BackendID:             google.BackendID("google"),
				Provider:              "google",
				Model:                 "test-model",
				ProviderStateContract: google.ProviderStateContract,
			})
			if err != nil {
				t.Fatal(err)
			}

			history := []model.Item{{Kind: model.ItemUserText, Text: "start"}}
			first, err := backend.Complete(t.Context(), replay.PrepareRequest(backend, model.Request{Items: history}), nil)
			if err != nil || first.StopReason != test.stop {
				t.Fatalf("first response=%+v error=%v, want stop=%q", first, err, test.stop)
			}
			var saved []map[string]any
			for _, item := range first.Items {
				for _, data := range item.ProviderData {
					if data.Kind == "gemini.parts.v1" {
						if err := json.Unmarshal(data.Data, &saved); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if !reflect.DeepEqual(saved, test.wantPart) {
				t.Fatalf("saved gemini.parts.v1 = %#v, want %#v", saved, test.wantPart)
			}

			accepted, err := replay.AcceptResponse(first)
			if err != nil {
				t.Fatal(err)
			}
			history = append(history, accepted.Items...)
			hasToolCall := false
			for _, item := range accepted.Items {
				if item.ToolCall != nil {
					hasToolCall = true
					history = append(history, model.Item{
						Kind:       model.ItemToolResult,
						ToolResult: &model.ToolResult{CallID: item.ToolCall.ID, Content: model.TextContent("found")},
					})
				}
			}
			if !hasToolCall {
				history = append(history, model.Item{Kind: model.ItemUserText, Text: "next"})
			}

			if _, err := backend.Complete(t.Context(), replay.PrepareRequest(backend, model.Request{Items: history}), nil); err != nil {
				t.Fatal(err)
			}
			if requests != 2 || !reflect.DeepEqual(replayed, test.wantPart) {
				t.Fatalf("requests=%d replayed parts = %#v, want %#v", requests, replayed, test.wantPart)
			}
		})
	}
}

func TestSavedReplayPartsFilterLegacyUnsignedEmptyText(t *testing.T) {
	var body struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	backend := newBackend(t, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if err := json.UnmarshalRead(request.Body, &body); err != nil {
			t.Fatal(err)
		}
		return googleResponse(`data: {"candidates":[{"content":{"parts":[{"text":"Done"}]},"finishReason":"STOP"}]}` + "\n\n"), nil
	})})

	owner := &model.ProviderContext{Backend: google.BackendID("google"), Epoch: "epoch-1"}
	request := model.Request{
		ProviderEpoch: owner.Epoch,
		Items: []model.Item{
			{Kind: model.ItemUserText, Text: "look up"},
			{
				Kind:            model.ItemReasoning,
				ResponseID:      "resp-1",
				ProviderContext: owner,
				ProviderData: []model.ProviderData{{
					Kind: "gemini.parts.v1",
					Data: jsontext.Value(`[
						{"text":"Checking"},
						{"functionCall":{"id":"native-call","name":"lookup","args":{"q":"x"}},"thoughtSignature":"call-sig"},
						{"thought":true,"text":""},
						{"text":""},
						{"text":"","futureMetadata":{"tag":"opaque"}},
						{"text":"","thoughtSignature":"empty-sig"}
					]`),
				}},
			},
			{Kind: model.ItemAssistantText, ResponseID: "resp-1", Text: "Checking"},
			{
				Kind:       model.ItemToolCall,
				ResponseID: "resp-1",
				ToolCall: &model.ToolCall{
					ID:           "call-1",
					Name:         "lookup",
					RawArguments: `{"q":"x"}`,
					ProviderReferences: []model.ProviderReference{{
						Kind:    "gemini.function_call_id.v1",
						Backend: owner.Backend,
						Epoch:   owner.Epoch,
						Data:    jsontext.Value(`"native-call"`),
					}},
				},
			},
			{Kind: model.ItemToolResult, ToolResult: &model.ToolResult{CallID: "call-1", Content: model.TextContent("found")}},
		},
	}

	if _, err := backend.Complete(t.Context(), request, nil); err != nil {
		t.Fatal(err)
	}
	wantModelParts := []map[string]any{
		{"text": "Checking"},
		{"functionCall": map[string]any{"id": "native-call", "name": "lookup", "args": map[string]any{"q": "x"}}, "thoughtSignature": "call-sig"},
		{"text": "", "futureMetadata": map[string]any{"tag": "opaque"}},
		{"text": "", "thoughtSignature": "empty-sig"},
	}
	if len(body.Contents) != 3 || body.Contents[1].Role != "model" || !reflect.DeepEqual(body.Contents[1].Parts, wantModelParts) {
		t.Fatalf("replayed contents = %#v, want model parts = %#v", body.Contents, wantModelParts)
	}
	wantToolResponse := []map[string]any{
		{"functionResponse": map[string]any{"id": "native-call", "name": "lookup", "response": map[string]any{"output": "found"}}},
	}
	if body.Contents[2].Role != "user" || !reflect.DeepEqual(body.Contents[2].Parts, wantToolResponse) {
		t.Fatalf("tool response parts = %#v, want %#v", body.Contents[2].Parts, wantToolResponse)
	}
}
