package model

import (
	"context"
	"encoding/json/jsontext"
	"time"
)

type ItemKind string

const (
	ItemUserText      ItemKind = "user_text"
	ItemBoundaryText  ItemKind = "boundary_text"
	ItemAssistantText ItemKind = "assistant_text"
	ItemReasoning     ItemKind = "reasoning_summary"
	ItemToolCall      ItemKind = "tool_call"
	ItemToolResult    ItemKind = "tool_result"
)

type Item struct {
	Kind ItemKind `json:"kind"`
	// ResponseID is a local ID grouping items from one accepted response.
	ResponseID      string           `json:"response_id,omitempty"`
	ProviderContext *ProviderContext `json:"provider_context,omitzero"`
	// ProviderData carries opaque replay state. Preserve it unchanged alongside
	// ProviderContext. Visible reasoning remains in Text.
	ProviderData []ProviderData `json:"provider_data,omitempty"`
	Text         string         `json:"text,omitempty"`
	// Content holds ordered user text and images, including image-only messages.
	// It is valid only for ItemUserText with empty Text; nil uses Text.
	// Tool results use ToolResult.Content.
	Content Content `json:"content,omitzero"`
	// Phase is the provider-reported assistant phase, such as "commentary" or
	// "final_answer". Preserve it when replaying assistant text.
	Phase      string      `json:"phase,omitempty"`
	ToolCall   *ToolCall   `json:"tool_call,omitzero"`
	ToolResult *ToolResult `json:"tool_result,omitzero"`
	// Details hold application metadata and stay out of model input.
	Details []Detail `json:"details,omitempty"`
}

// UserContent returns Content when non-nil, otherwise Text as one part.
// It borrows Content, including image bytes; use Clone for an independent copy.
func (item Item) UserContent() Content {
	if item.Content != nil {
		return item.Content
	}
	return TextContent(item.Text)
}

// ProviderContext binds an item's opaque state to a backend and replay epoch.
// ReplayContext.AcceptResponse assigns it when accepting provider output.
type ProviderContext struct {
	Backend string `json:"backend"`
	Epoch   string `json:"epoch"`
}

type ProviderData struct {
	Kind string         `json:"kind"`
	Data jsontext.Value `json:"data"`
}

type ToolCall struct {
	// ID is assigned by ReplayContext.AcceptResponse. Use it as ToolResult.CallID.
	ID   string `json:"id"`
	Name string `json:"name"`
	// RawArguments is a normalized JSON object; empty provider input is {}.
	RawArguments       string              `json:"raw_arguments"`
	ProviderReferences []ProviderReference `json:"provider_references,omitempty"`
}

// ProviderReference carries adapter-owned replay identity in saved tool
// calls. Kind identifies the adapter payload; Backend and Epoch bind it to a
// provider selection. Empty Backend and Epoch identify a legacy reference.
type ProviderReference struct {
	Kind    string         `json:"kind"`
	Backend string         `json:"backend"`
	Epoch   string         `json:"epoch"`
	Data    jsontext.Value `json:"data"`
}

// MatchesReplayContext reports whether a reference of kind belongs to the
// selected backend epoch. A legacy unattributed reference matches only when
// the selected epoch is also empty.
func (reference ProviderReference) MatchesReplayContext(kind, backend, epoch string) bool {
	if reference.Kind != kind {
		return false
	}
	if reference.Backend == "" && reference.Epoch == "" && epoch == "" {
		return true
	}
	return reference.Backend == backend && reference.Epoch == epoch
}

type ToolResult struct {
	CallID  string   `json:"call_id"`
	Content Content  `json:"content"`
	Details []Detail `json:"details,omitempty"`
	Error   bool     `json:"error,omitzero"`
	Unknown bool     `json:"unknown,omitzero"`
}

type Detail struct {
	Kind string         `json:"kind"`
	Data jsontext.Value `json:"data"`
}

type ToolSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// InputSchema must be a JSON Schema with top-level type object.
	InputSchema  jsontext.Value `json:"input_schema"`
	ParallelSafe bool           `json:"parallel_safe,omitzero"`
}

// ConversationSummaryPrefix introduces compacted history to a model.
const ConversationSummaryPrefix = "Conversation summary:\n"

type Request struct {
	SessionID     string
	ProviderEpoch string
	Instructions  string
	Summary       string
	// Items carries conversation history. Built-in backends allow at most
	// 16 images and 16 MiB of image data across user messages and tool results.
	Items []Item
	Tools []ToolSpec
	// ToolChoice controls new tool calls while retaining Tools and tool history.
	// The zero value leaves selection to the provider; ToolChoiceNone requests
	// an answer without further calls. The caller decides which calls to execute.
	ToolChoice ToolChoice
	// MaxOutputTokens requests a provider-side generation limit. Zero keeps the
	// route default; negative values are invalid. OpenAI, Anthropic, and DeepSeek
	// count reasoning within this limit; compatible services may count differently.
	// Routes known not to support it return ErrOutputLimitUnsupported before sending.
	MaxOutputTokens int
	// StreamIdleTimeout bounds silence between provider stream payloads. Zero
	// leaves this concern to the backend implementation or caller context.
	StreamIdleTimeout time.Duration
}

type Info struct {
	// BackendID identifies the provider and protocol.
	BackendID       string `json:"backend"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ProviderStateContract identifies the rules for opaque replay state.
	// Changing it starts a fresh ReplayContext even for the same model.
	ProviderStateContract ProviderStateContract `json:"provider_state_contract,omitempty"`
	// ImageInputUnsupported reports routes known not to accept images.
	// False does not guarantee image support.
	ImageInputUnsupported  bool `json:"image_input_unsupported,omitzero"`
	ContextWindow          int  `json:"context_window,omitzero"`
	ContextWindowEstimated bool `json:"context_window_estimated,omitzero"`
	// CompactionThreshold is the preferred input size in tokens before
	// automatic history reduction. Zero uses the agent's full input budget.
	CompactionThreshold int `json:"compaction_threshold,omitzero"`
	MaxRequestBytes     int `json:"max_request_bytes,omitzero"`
	MaxCompletionBytes  int `json:"max_completion_bytes,omitzero"`
	// Endpoint reports the provider base URL without credentials, query, or
	// fragment. Connection.Endpoint includes the generation API path as well.
	// This field does not configure requests or authorization.
	Endpoint string `json:"endpoint,omitempty"`
}

// Response includes observed usage even when Complete returns an error.
type Response struct {
	Items      []Item
	Usage      Usage
	StopReason string
}

const StopReasonOutputLimit = "output_limit"

type StreamEventKind string

const (
	EventTextDelta             StreamEventKind = "text_delta"
	EventReasoningSummaryDelta StreamEventKind = "reasoning_summary_delta"
	// EventTextMetadata carries no Text. It reports the Phase of BlockID when
	// a streamed output item reports a new phase, possibly after the block's
	// text. A phase first reported by the final response appears only in
	// Response.Items.
	EventTextMetadata StreamEventKind = "text_metadata"
)

// StreamEvent reports progress of one Complete call. Response.Items remain
// authoritative for the content and phase of accepted output.
type StreamEvent struct {
	Kind StreamEventKind
	Text string
	// BlockID groups one assistant text block within a Complete call.
	// Empty means the backend does not attribute text to blocks.
	BlockID string
	// Phase is the provider-reported phase of BlockID, such as "commentary"
	// or "final_answer". Empty means it is not known yet.
	Phase string
}

// Backend executes one model attempt and owns protocol-specific replay policy.
type Backend interface {
	Complete(context.Context, Request, func(StreamEvent)) (Response, error)
	// ProjectModelItems applies adapter replay policy after ReplayContext ownership
	// filtering. It may filter reasoning items in place, preserving order and
	// every other item. Replay data and content are read-only. The backend must
	// not retain the slice.
	ProjectModelItems([]Item) []Item
}

// ItemProjection supplies the format-specific parts of a history estimate.
// OpaqueReasoningBytes fills a zeroed slice parallel to the projected response
// with lengths of replayed opaque fields, grouped with their reasoning item.
// The response is borrowed read-only.
type ItemProjection struct {
	ProjectModelItems    func([]Item) []Item
	OpaqueReasoningBytes func(response []Item, bytes []int)
}

// OpaqueReasoningSizer is optional for backends that replay opaque reasoning.
type OpaqueReasoningSizer interface {
	OpaqueReasoningBytes(response []Item, bytes []int)
}

// ResponseStateReconciler is an optional backend capability for replay state
// bound to response content. Hosts that sanitize responses call it on an owned
// copy of the sanitized items before accepting or storing them. It may discard
// incompatible provider state and empty reasoning placeholders, but must keep
// semantic content, tool calls, and their order. It must not retain the slice.
type ResponseStateReconciler interface {
	ReconcileResponseState([]Item) []Item
}

// ProviderStateContract identifies how an adapter stores and replays opaque data.
type ProviderStateContract string
