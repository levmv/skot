package chatcompletions

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/levmv/skot/internal/modelhttp"
	"github.com/levmv/skot/internal/modelinput"
	"github.com/levmv/skot/model"
)

// ReasoningEffortEncoding selects the explicitly supported wire field for a
// route. The zero value sends no reasoning control.
type ReasoningEffortEncoding string

const (
	ReasoningEffortTopLevel ReasoningEffortEncoding = "reasoning_effort"
	ReasoningEffortNested   ReasoningEffortEncoding = "reasoning"
	// ReasoningEffortThinking uses DeepSeek's thinking switch: "off" disables
	// thinking; other values enable it and set reasoning_effort.
	ReasoningEffortThinking ReasoningEffortEncoding = "thinking"
)

const reasoningEffortOff = "off"

// ReasoningReplayPolicy controls which provider-owned reasoning summaries may
// be returned on later requests. The zero value replays none.
type ReasoningReplayPolicy string

const (
	ReasoningReplayCurrentTurn ReasoningReplayPolicy = "current_turn"
	// DeepSeek retains all prior reasoning when the request defines tools,
	// including assistant replies that did not call a tool.
	// https://api-docs.deepseek.com/guides/thinking_mode/
	ReasoningReplayAllTurns ReasoningReplayPolicy = "all_turns"
)

// RouteTraits contains only demonstrated Chat Completions route differences.
// Optional request extensions stay disabled in the zero value.
type RouteTraits struct {
	ReasoningEffort ReasoningEffortEncoding
	ReasoningReplay ReasoningReplayPolicy
	PromptCacheKey  bool
	// UseMaxCompletionTokens selects OpenAI's field instead of max_tokens.
	UseMaxCompletionTokens bool
}

func (traits RouteTraits) validate(reasoningEffort string) error {
	switch traits.ReasoningEffort {
	case "", ReasoningEffortTopLevel, ReasoningEffortNested, ReasoningEffortThinking:
	default:
		return fmt.Errorf("unsupported reasoning effort encoding %q", traits.ReasoningEffort)
	}
	switch traits.ReasoningReplay {
	case "", ReasoningReplayCurrentTurn, ReasoningReplayAllTurns:
	default:
		return fmt.Errorf("unsupported reasoning replay policy %q", traits.ReasoningReplay)
	}
	if reasoningEffort != "" && traits.ReasoningEffort == "" {
		return errors.New("reasoning effort is not supported by this route")
	}
	return nil
}

func (traits RouteTraits) ProviderStateContract() model.ProviderStateContract {
	switch traits.ReasoningReplay {
	case ReasoningReplayAllTurns:
		return "chat_completions.reasoning_replay.all_turns.v1"
	case ReasoningReplayCurrentTurn:
		return "chat_completions.reasoning_replay.current_turn.v1"
	default:
		return ""
	}
}

type chatRequest struct {
	Model               string           `json:"model"`
	Messages            []chatMessage    `json:"messages"`
	Tools               []chatTool       `json:"tools,omitempty"`
	ToolChoice          model.ToolChoice `json:"tool_choice,omitempty"`
	Stream              bool             `json:"stream"`
	StreamOptions       *streamOptions   `json:"stream_options,omitzero"`
	PromptCacheKey      string           `json:"prompt_cache_key,omitempty"`
	ReasoningEffort     string           `json:"reasoning_effort,omitempty"`
	Reasoning           *reasoningConfig `json:"reasoning,omitzero"`
	Thinking            *thinkingControl `json:"thinking,omitzero"`
	MaxTokens           int              `json:"max_tokens,omitzero"`
	MaxCompletionTokens int              `json:"max_completion_tokens,omitzero"`
}

type reasoningConfig struct {
	Effort string `json:"effort"`
}

type thinkingControl struct {
	Type string `json:"type"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role             string         `json:"role"`
	Content          chatContent    `json:"content"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
}

type chatContent struct {
	Text  string
	Parts []chatContentPart
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitzero"`
}

type chatImageURL struct {
	URL string `json:"url"`
}

func textChatContent(text string) chatContent { return chatContent{Text: text} }

func (content chatContent) MarshalJSON() ([]byte, error) {
	if content.Parts == nil {
		return json.Marshal(content.Text, json.Deterministic(true))
	}
	return json.Marshal(content.Parts, json.Deterministic(true))
}

func (content *chatContent) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) != 0 && data[0] == '"' {
		content.Parts = nil
		return json.Unmarshal(data, &content.Text)
	}
	content.Text = ""
	return json.Unmarshal(data, &content.Parts)
}

type chatTool struct {
	Type     string             `json:"type"`
	Function chatToolDefinition `json:"function"`
}

type chatToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  jsontext.Value `json:"parameters"`
}

type wireToolCall struct {
	Index    *int             `json:"index,omitzero"`
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function wireFunctionCall `json:"function"`
}

type wireFunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type streamChunk struct {
	completionFields
	Choices []streamChoice `json:"choices"`
}

type streamChoice struct {
	choiceFields
	Delta streamDelta `json:"delta"`
}

type streamDelta struct {
	Content          string         `json:"content,omitempty"`
	Refusal          string         `json:"refusal,omitempty"`
	ReasoningContent *string        `json:"reasoning_content,omitzero"`
	Reasoning        string         `json:"reasoning,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
}

func (delta streamDelta) reasoningText() string {
	if delta.ReasoningContent != nil {
		return *delta.ReasoningContent
	}
	return delta.Reasoning
}

type apiError = modelhttp.ProviderErrorEnvelope

func (backend *Backend) buildRequest(request model.Request) (chatRequest, error) {
	if request.MaxOutputTokens == 0 {
		request.MaxOutputTokens = backend.defaultMaxOutputTokens
	}
	if err := request.ToolChoice.Validate(); err != nil {
		return chatRequest{}, err
	}
	if err := modelinput.ValidateContent(request, backend.imageInputUnsupported); err != nil {
		return chatRequest{}, err
	}
	if request.MaxOutputTokens < 0 {
		return chatRequest{}, errors.New("max output tokens cannot be negative")
	}
	// Direct callers may supply unprojected, caller-owned items. Project a copy.
	request.Items = backend.ProjectModelItems(append([]model.Item(nil), request.Items...))
	messages, err := backend.buildMessages(request)
	if err != nil {
		return chatRequest{}, err
	}
	toolSpecs, err := model.NormalizeToolSpecs(request.Tools)
	if err != nil {
		return chatRequest{}, err
	}
	tools := make([]chatTool, 0, len(toolSpecs))
	for _, tool := range toolSpecs {
		tools = append(tools, chatTool{
			Type: "function",
			Function: chatToolDefinition{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.InputSchema,
			},
		})
	}
	wireRequest := chatRequest{
		Model:         backend.apiModel,
		Messages:      messages,
		Tools:         tools,
		ToolChoice:    request.ToolChoice,
		Stream:        true,
		StreamOptions: &streamOptions{IncludeUsage: true},
	}
	if backend.reasoningEffort != "" {
		switch backend.traits.ReasoningEffort {
		case ReasoningEffortNested:
			wireRequest.Reasoning = &reasoningConfig{Effort: backend.reasoningEffort}
		case ReasoningEffortTopLevel:
			wireRequest.ReasoningEffort = backend.reasoningEffort
		case ReasoningEffortThinking:
			if backend.reasoningEffort == reasoningEffortOff {
				wireRequest.Thinking = &thinkingControl{Type: "disabled"}
				break
			}
			wireRequest.Thinking = &thinkingControl{Type: "enabled"}
			wireRequest.ReasoningEffort = backend.reasoningEffort
		}
	}
	if backend.traits.PromptCacheKey {
		wireRequest.PromptCacheKey = request.SessionID
	}
	if backend.traits.UseMaxCompletionTokens {
		wireRequest.MaxCompletionTokens = request.MaxOutputTokens
	} else {
		wireRequest.MaxTokens = request.MaxOutputTokens
	}
	return wireRequest, nil
}

func (backend *Backend) buildMessages(request model.Request) ([]chatMessage, error) {
	messages := make([]chatMessage, 0, len(request.Items)+1)
	if request.Instructions != "" {
		messages = append(messages, chatMessage{Role: "system", Content: textChatContent(request.Instructions)})
	}
	if request.Summary != "" {
		messages = append(messages, chatMessage{Role: "system", Content: textChatContent(model.ConversationSummaryPrefix + request.Summary)})
	}
	callIDs := make(map[string]string)
	for index := 0; index < len(request.Items); {
		item := request.Items[index]
		switch item.Kind {
		case model.ItemUserText:
			messages = append(messages, chatMessage{Role: "user", Content: userChatContent(item.UserContent())})
			index++

		case model.ItemBoundaryText:
			messages = append(messages, chatMessage{Role: "system", Content: textChatContent(item.Text)})
			index++

		case model.ItemAssistantText, model.ItemReasoning, model.ItemToolCall:
			if item.ResponseID == "" {
				return nil, fmt.Errorf("assistant item %d has no response ID", index)
			}
			responseID := item.ResponseID
			message := chatMessage{Role: "assistant"}
			for index < len(request.Items) && request.Items[index].ResponseID == responseID {
				part := request.Items[index]
				switch part.Kind {
				case model.ItemAssistantText:
					message.Content.Text += part.Text
				case model.ItemReasoning:
					if backend.matchesProviderContext(part.ProviderContext, request.ProviderEpoch) {
						message.ReasoningContent += part.Text
					}
				case model.ItemToolCall:
					if part.ToolCall == nil || part.ToolCall.ID == "" || part.ToolCall.Name == "" {
						return nil, fmt.Errorf("assistant item %d has an invalid tool call", index)
					}
					arguments, err := model.NormalizeToolArguments(part.ToolCall.RawArguments)
					if err != nil {
						return nil, fmt.Errorf("assistant item %d has invalid tool arguments: %w", index, err)
					}
					providerID := backend.providerCallID(*part.ToolCall, request.ProviderEpoch)
					callIDs[part.ToolCall.ID] = providerID
					message.ToolCalls = append(message.ToolCalls, wireToolCall{
						ID:   providerID,
						Type: "function",
						Function: wireFunctionCall{
							Name:      part.ToolCall.Name,
							Arguments: arguments,
						},
					})
				default:
					return nil, fmt.Errorf("response %q contains item kind %q", responseID, part.Kind)
				}
				index++
			}
			messages = append(messages, message)

		case model.ItemToolResult:
			var imageParts []chatContentPart
			for index < len(request.Items) && request.Items[index].Kind == model.ItemToolResult {
				result := request.Items[index].ToolResult
				if result == nil || result.CallID == "" {
					return nil, fmt.Errorf("tool result item %d is invalid", index)
				}
				providerID := callIDs[result.CallID]
				if providerID == "" {
					providerID = result.CallID
				}
				text := result.Content.Text()
				if text == "" && result.Content.HasImage() {
					text = "Tool returned image content."
				}
				messages = append(messages, chatMessage{
					Role: "tool", Content: textChatContent(text), ToolCallID: providerID,
				})
				for _, part := range result.Content {
					if part.Kind != model.ContentPartImage || part.Image == nil {
						continue
					}
					imageParts = append(imageParts,
						chatContentPart{Type: "text", Text: "Image returned by tool call " + result.CallID + ":"},
						chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: imageDataURL(*part.Image)}},
					)
				}
				index++
			}
			if len(imageParts) != 0 {
				messages = append(messages, chatMessage{Role: "user", Content: chatContent{Parts: imageParts}})
			}

		default:
			return nil, fmt.Errorf("unsupported model item kind %q", item.Kind)
		}
	}
	return messages, nil
}

func userChatContent(content model.Content) chatContent {
	if !content.HasImage() {
		return textChatContent(content.Text())
	}
	parts := make([]chatContentPart, 0, len(content))
	for _, part := range content {
		switch part.Kind {
		case model.ContentPartText:
			if part.Text != "" {
				parts = append(parts, chatContentPart{Type: "text", Text: part.Text})
			}
		case model.ContentPartImage:
			parts = append(parts, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: imageDataURL(*part.Image)}})
		}
	}
	return chatContent{Parts: parts}
}

func imageDataURL(image model.ImageContent) string {
	return "data:" + strings.ToLower(strings.TrimSpace(image.MediaType)) + ";base64," + base64.StdEncoding.EncodeToString(image.Data)
}

// finishReasons is closed: unknown values are rejected. Gateway aliases
// normalize to agent reasons, while incomplete provider values remain visible.
// Anthropic-shaped aliases support gateways proxying those models through Chat
// Completions.
var finishReasons = map[string]string{
	"stop":                          "stop",
	"end_turn":                      "stop",
	"stop_sequence":                 "stop",
	"tool_calls":                    "tool_calls",
	"function_call":                 "tool_calls",
	"tool_use":                      "tool_calls",
	"length":                        "length",
	"max_tokens":                    "max_tokens",
	"max_output_tokens":             "max_output_tokens",
	"model_context_window_exceeded": "model_context_window_exceeded",
	"content_filter":                "content_filter",
	"refusal":                       "refusal",
	"pause_turn":                    "pause_turn",
	"insufficient_system_resource":  "insufficient_system_resource",
}

func (backend *Backend) normalizeFinishReason(reason string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(reason))
	normalized, known := finishReasons[trimmed]
	if !known {
		return "", modelhttp.UnsupportedCompletionReasonError(backend.provider, reason)
	}
	return normalized, nil
}

// ProjectModelItems applies the route's reasoning replay policy. All-turn replay
// keeps all reasoning; current-turn replay keeps reasoning after the last user
// message; the zero policy drops it.
func (backend *Backend) ProjectModelItems(items []model.Item) []model.Item {
	return backend.traits.ReasoningReplay.ProjectModelItems(items)
}

// ProjectModelItems applies the policy in place without a model connection.
// The caller must first filter provider ownership, as for Backend.ProjectModelItems.
func (policy ReasoningReplayPolicy) ProjectModelItems(items []model.Item) []model.Item {
	lastUser := -1
	if policy == ReasoningReplayCurrentTurn {
		for index, item := range items {
			if item.Kind == model.ItemUserText {
				lastUser = index
			}
		}
	}

	projected := items[:0]
	for index, item := range items {
		if item.Kind == model.ItemReasoning {
			keep := false
			switch policy {
			case ReasoningReplayAllTurns:
				keep = true
			case ReasoningReplayCurrentTurn:
				keep = index > lastUser
			}
			if !keep {
				continue
			}
		}
		projected = append(projected, item)
	}
	return projected
}

func (backend *Backend) providerCallID(call model.ToolCall, epoch string) string {
	for _, reference := range call.ProviderReferences {
		if !reference.MatchesReplayContext(backend.callIDReferenceKind(), backend.backendID(), epoch) {
			continue
		}
		var value string
		if json.Unmarshal(reference.Data, &value) == nil && value != "" {
			return value
		}
	}
	return call.ID
}

func (backend *Backend) matchesProviderContext(providerContext *model.ProviderContext, epoch string) bool {
	if providerContext == nil {
		return epoch == ""
	}
	return providerContext.Backend == backend.backendID() && providerContext.Epoch == epoch
}

type toolCallAccumulator struct {
	// Keep builders at stable addresses as the slice grows.
	calls []*toolCallBuffer
}

type toolCallBuffer struct {
	id        string
	kind      string
	name      strings.Builder
	arguments strings.Builder
}

const maxToolCallsPerCompletion = 1024

func (accumulator *toolCallAccumulator) merge(deltas []wireToolCall) error {
	for _, delta := range deltas {
		index := len(accumulator.calls)
		if delta.Index != nil {
			index = *delta.Index
		} else if len(accumulator.calls) > 0 {
			index = len(accumulator.calls) - 1
			if delta.ID != "" && accumulator.calls[index].id != "" && accumulator.calls[index].id != delta.ID {
				index = len(accumulator.calls)
			}
		}
		if index < 0 {
			return fmt.Errorf("tool call index %d is negative", index)
		}
		if index >= maxToolCallsPerCompletion {
			return fmt.Errorf("tool call index %d exceeds limit %d", index, maxToolCallsPerCompletion)
		}
		for len(accumulator.calls) <= index {
			accumulator.calls = append(accumulator.calls, &toolCallBuffer{kind: "function"})
		}
		call := accumulator.calls[index]
		if delta.ID != "" {
			if call.id != "" && call.id != delta.ID {
				return fmt.Errorf("tool call index %d received conflicting IDs %q and %q", index, call.id, delta.ID)
			}
			for existingIndex, existing := range accumulator.calls {
				if existingIndex != index && existing.id == delta.ID {
					return fmt.Errorf("tool call ID %q appeared at both index %d and index %d", delta.ID, existingIndex, index)
				}
			}
			call.id = delta.ID
		}
		if delta.Type != "" {
			call.kind = delta.Type
		}
		call.name.WriteString(delta.Function.Name)
		call.arguments.WriteString(delta.Function.Arguments)
	}
	return nil
}

func (accumulator *toolCallAccumulator) snapshot() []wireToolCall {
	result := make([]wireToolCall, 0, len(accumulator.calls))
	for _, call := range accumulator.calls {
		if call.id == "" && call.name.Len() == 0 && call.arguments.Len() == 0 {
			continue
		}
		result = append(result, wireToolCall{
			ID: call.id, Type: call.kind,
			Function: wireFunctionCall{
				Name: call.name.String(), Arguments: call.arguments.String(),
			},
		})
	}
	return result
}
