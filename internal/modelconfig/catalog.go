package modelconfig

import (
	"fmt"
	"net/http"
	"strings"

	modelapi "github.com/levmv/skot/model"
	"github.com/levmv/skot/model/anthropic"
	"github.com/levmv/skot/model/chatcompletions"
	"github.com/levmv/skot/model/google"
	responsemodel "github.com/levmv/skot/model/responses"
	"github.com/levmv/skot/model/transport"
)

const FallbackContextWindow = 128 * 1024

type Compatibility string

const (
	Supported   Compatibility = "supported"
	Unverified  Compatibility = "unverified"
	Unsupported Compatibility = "unsupported"
)

// Spec is one reviewed local declaration. Nil/zero optional fields inherit
// the provider route defaults; it is deliberately not an exhaustive registry.
type Spec struct {
	URI             string
	Name            string
	API             API
	APIModel        string
	ContextWindow   int
	MaxOutputTokens int
	// ImageInputUnsupported is a reviewed negative route fact. Its zero value
	// deliberately leaves image delivery optimistic for new and unknown models.
	ImageInputUnsupported  bool
	ReasoningEfforts       []string
	ChatTraits             *chatcompletions.RouteTraits
	ResponsesTraits        *responsemodel.RouteTraits
	DropMismatchedThinking bool
	// Compatibility overrides the supported default for a reviewed declaration.
	Compatibility Compatibility
}

type Overrides struct {
	Registry        *Registry
	BaseURL         string
	API             API
	ContextWindow   int
	RequestEncoding transport.RequestEncoding
}

// WithSelection adds metadata carried by one model selection. Process-wide
// overrides win because they are the more recent explicit instruction.
func (overrides Overrides) WithSelection(uri, api string, contextWindow int) Overrides {
	if overrides.API == "" {
		overrides.API = overrides.Registry.SelectionAPI(uri, api)
	}
	if overrides.ContextWindow == 0 {
		overrides.ContextWindow = overrides.Registry.SelectionContextWindow(uri, contextWindow)
	}
	return overrides
}

// SelectionAPI is the protocol a user attached to one undeclared route.
// It stops applying as soon as this build declares that route: a reviewed
// declaration owns the protocol, and the remembered guess is then discarded
// rather than competing with it.
func SelectionAPI(uri, api string) API {
	value := API(strings.ToLower(strings.TrimSpace(api)))
	if value == "" || !KnownAPI(value) {
		return ""
	}
	if _, declared := CatalogSpec(uri); declared {
		return ""
	}
	return value
}

// SelectionContextWindow is user-supplied metadata for one undeclared
// route. A later reviewed declaration replaces the remembered value.
func SelectionContextWindow(uri string, contextWindow int) int {
	if _, declared := CatalogSpec(uri); declared {
		return 0
	}
	return contextWindow
}

type Enrichment struct {
	ContextWindow          int
	ContextWindowEstimated bool
}

// Route is the immutable, secret-free contract consumed by one
// adapter construction. Resolution is pure and never owns an HTTP client.
type Route struct {
	URI                    string
	Provider               string
	Model                  string
	APIModel               string
	API                    API
	BaseURL                string
	Header                 http.Header
	Credentialless         bool
	AuthNone               bool
	CredentialRequired     bool
	CredentialEnvironment  *string
	CustomEndpoint         bool
	ImageInputUnsupported  bool
	ContextWindow          int
	ContextWindowEstimated bool
	CompactionThreshold    int
	MaxOutputTokens        int
	DropMismatchedThinking bool
	ReasoningEffort        string
	ReasoningEfforts       []string // Choices shown in the model menu.
	ChatTraits             chatcompletions.RouteTraits
	ResponsesTraits        responsemodel.RouteTraits
	Compatibility          Compatibility
	ProviderStateContract  modelapi.ProviderStateContract
	ResponseProfile        modelapi.ResponseProfile
	RequestEncoding        transport.RequestEncoding
}

var Catalog = []Spec{
	// Native GPT-6 routes use Responses for tool calling and the documented
	// input limit (the full context window also includes output tokens).
	// https://developers.openai.com/api/docs/guides/latest-model
	{
		URI: "openai/gpt-6.3-astra", Name: "GPT 6.3 Astra", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6.2-astra", Name: "GPT 6.2 Astra", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6.2-sol", Name: "GPT 6.2 Sol", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6.1-terra", Name: "GPT 6.1 Terra", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6.1-sol", Name: "GPT 6.1 Sol", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6-astra", Name: "GPT 6 Astra", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6-sol", Name: "GPT 6 Sol", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	{
		URI: "openai/gpt-6-luna", Name: "GPT 6 Luna", API: Responses,
		ContextWindow: 922_000, ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto, EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true},
	},
	// Subscription limits use the Codex catalog's max_context_window. Include
	// only the reasoning efforts sent in Responses requests.
	// https://github.com/openai/codex/blob/main/codex-rs/models-manager/models.json
	// https://github.com/openai/codex/blob/rust-v0.173.0/codex-rs/protocol/src/openai_models/reasoning_effort.rs
	// The bundled catalog can still list models retired for ChatGPT sign-in.
	// https://learn.chatgpt.com/docs/models
	{
		URI: "openai-codex/gpt-6.3-astra", Name: "ChatGPT · GPT 6.3 Astra", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6.2-astra", Name: "ChatGPT · GPT 6.2 Astra", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6.2-sol", Name: "ChatGPT · GPT 6.2 Sol", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6.1-terra", Name: "ChatGPT · GPT 6.1 Terra", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6.1-sol", Name: "ChatGPT · GPT 6.1 Sol", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6-astra", Name: "ChatGPT · GPT 6 Astra", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6-sol", Name: "ChatGPT · GPT 6 Sol", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-6-luna", Name: "ChatGPT · GPT 6 Luna", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	{
		URI: "openai-codex/gpt-5.6-luna", Name: "ChatGPT · GPT 5.6 Luna", API: Responses,
		ContextWindow: 872_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	// Native Flash exposes off/low/high/max. The thinking switch expresses off;
	// enabled requests pair it with reasoning_effort.
	// https://api-docs.deepseek.com/guides/thinking_mode/
	{
		URI: "deepseek/deepseek-flash", Name: "DeepSeek V4.1 Flash", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "off", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortThinking,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "deepseek/deepseek-v4-pro", Name: "DeepSeek V4 Pro", ContextWindow: 1_000_000,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{"", "off", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortThinking,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	// https://platform.claude.com/docs/en/build-with-claude/effort
	{
		URI: "anthropic/claude-opus-5", Name: "Claude Opus 5", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
	},
	// These models bind thinking signatures to the preceding conversation context.
	// https://platform.claude.com/docs/en/build-with-claude/preserved-thinking
	{
		URI: "anthropic/claude-opus-5-6", Name: "Claude Opus 5.6", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-sonnet-5-6", Name: "Claude Sonnet 5.6", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-opus-5-5", Name: "Claude Opus 5.5", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-sonnet-5-5", Name: "Claude Sonnet 5.5", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-haiku-5-5", Name: "Claude Haiku 5.5", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-fable-5-2", Name: "Claude Fable 5.2", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{
		URI: "anthropic/claude-fable-5-1", Name: "Claude Fable 5.1", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true, Compatibility: Unverified,
	},
	{URI: "openrouter/free", Name: "OpenRouter Free"},
	{URI: "openrouter/~x-ai/grok-latest", Name: "Grok Latest"},
	{URI: "openrouter/~moonshotai/kimi-latest", Name: "Kimi Latest"},
	{URI: "openrouter/~google/gemini-pro-latest", Name: "Gemini Pro Latest"},
	// https://aistudio.google.com/docs/thinking
	{
		URI: "google/gemini-helium", Name: "Gemini Helium", API: Gemini,
		ContextWindow:    1_048_576,
		ReasoningEfforts: []string{"", "minimal", "low", "medium", "high", "xhigh"},
	},
	{
		URI: "google/gemini-4-neon", Name: "Gemini Neon", API: Gemini,
		ContextWindow:    1_048_576,
		ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh"},
	},
	{
		URI: "google/gemini-4-carbon", Name: "Gemini Carbon", API: Gemini,
		ContextWindow:    1_048_576,
		ReasoningEfforts: []string{"", "low", "medium", "high"},
	},
	// Availability, protocols, limits, and efforts:
	// https://opencode.ai/inference/go/v1/models (2026-12-26).
	{
		URI: "opencode-go/gemini-4-argon", Name: "OpenCode Go · Gemini 4 Argon", API: Gemini,
		ContextWindow:    1_048_576,
		ReasoningEfforts: []string{"", "low", "medium", "high"},
	},
	{
		URI: "opencode-go/claude-haiku-5-5", Name: "OpenCode Go · Claude Haiku 5.5", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		DropMismatchedThinking: true,
	},
	{
		URI: "opencode-go/gpt-6-luna", Name: "OpenCode Go · GPT 6 Luna", API: Responses,
		ContextWindow:    922_000,
		ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits:  &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto},
	},
	{
		URI: "opencode-go/gpt-5.6-luna", Name: "OpenCode Go · GPT 5.6 Luna", API: Responses,
		ContextWindow:    922_000,
		ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits:  &responsemodel.RouteTraits{ReasoningSummary: responsemodel.ReasoningSummaryAuto},
	},
	{
		URI: "opencode-go/deepseek-v4.1-flash", Name: "OpenCode Go · DeepSeek V4.1 Flash", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/deepseek-v4.1-flash-fast", Name: "OpenCode Go · DeepSeek V4.1 Flash Fast", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/deepseek-v4-pro", Name: "OpenCode Go · DeepSeek V4 Pro", ContextWindow: 1_000_000,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{"", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	// Kimi K3 models preserve reasoning across user turns as well as tool calls.
	// https://platform.kimi.ai/docs/guide/use-thinking-models
	{
		URI: "opencode-go/kimi-k3.2-flash", Name: "OpenCode Go · Kimi K3.2 Flash", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/kimi-k3.1-pro", Name: "OpenCode Go · Kimi K3.1 Pro", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/kimi-k3.1-pro-fast", Name: "OpenCode Go · Kimi K3.1 Pro Fast", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/kimi-k3", Name: "OpenCode Go · Kimi K3", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{"", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/grok-4.7", Name: "OpenCode Go · Grok 4.7", API: Responses,
		ContextWindow: 500_000, ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh"},
		ResponsesTraits: &responsemodel.RouteTraits{},
	},
	{
		URI: "opencode-go/muse-ember-1.1", Name: "OpenCode Go · Muse Ember 1.1", API: Responses,
		ContextWindow: 1_048_576, ReasoningEfforts: []string{"", "minimal", "low", "medium", "high", "xhigh", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{},
	},
	{
		URI: "opencode-go/subq-savant-1.5", Name: "OpenCode Go · SubQ Savant 1.5", API: Responses,
		ContextWindow: 4_194_304, ReasoningEfforts: []string{"", "low", "high", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{},
	},
	{
		URI: "opencode-go/subq-savant-1.4", Name: "OpenCode Go · SubQ Savant 1.4", API: Responses,
		ContextWindow: 4_194_304, ReasoningEfforts: []string{"", "low", "high", "max"},
		ResponsesTraits: &responsemodel.RouteTraits{},
	},
	// GLM-5.4 preserves prior turns' reasoning by default.
	// https://docs.z.ai/guides/capabilities/thinking-mode
	{
		URI: "opencode-go/glm-5.4", Name: "OpenCode Go · GLM-5.4", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/glm-5.3-flash", Name: "OpenCode Go · GLM-5.3-Flash", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayCurrentTurn,
		},
	},
	{
		URI: "opencode-go/glm-5.3", Name: "OpenCode Go · GLM-5.3", ContextWindow: 1_000_000,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayCurrentTurn,
		},
	},
	{
		URI: "opencode-go/glm-5.3-fast", Name: "OpenCode Go · GLM-5.3 Fast", ContextWindow: 1_000_000,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{"", "low", "high", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayCurrentTurn,
		},
	},
	// Iceman uses reasoning_details. Leave reasoning_content replay disabled.
	{
		URI: "opencode-go/iceman-contributor-free", Name: "OpenCode Go · Iceman Contributor Free", ContextWindow: 917_504,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{""}, ChatTraits: &chatcompletions.RouteTraits{},
	},
	// LongCat recommends retaining reasoning_content across turns in thinking mode.
	// https://huggingface.co/meituan-longcat/LongCat-2.5#model-usage
	{
		URI: "opencode-go/longcat-2.5", Name: "OpenCode Go · LongCat 2.5", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{""},
		ChatTraits:       &chatcompletions.RouteTraits{ReasoningReplay: chatcompletions.ReasoningReplayAllTurns},
	},
	{
		URI: "opencode-go/step-5", Name: "OpenCode Go · Step 5", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayCurrentTurn,
		},
	},
	// MiMo thinks by default and expects reasoning_content back across turns.
	// https://mimo.mi.com/docs/en-US/usage-guide/passing-back-reasoning_content
	{
		URI: "opencode-go/mimo-v2.6-flash", Name: "OpenCode Go · MiMo V2.6 Flash", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{""},
		ChatTraits:       &chatcompletions.RouteTraits{ReasoningReplay: chatcompletions.ReasoningReplayAllTurns},
	},
	{
		URI: "opencode-go/mimo-v2.6-pro", Name: "OpenCode Go · MiMo V2.6 Pro", ContextWindow: 1_048_576,
		ReasoningEfforts: []string{""},
		ChatTraits:       &chatcompletions.RouteTraits{ReasoningReplay: chatcompletions.ReasoningReplayAllTurns},
	},
	// Beam requires reasoning_content on every prior assistant message.
	// https://developers.reflection.ai/reasoning#reasoning-in-multi-turn-conversations
	{
		URI: "opencode-go/beam-contributor", Name: "OpenCode Go · Beam Contributor", ContextWindow: 1_048_576,
		ImageInputUnsupported: true,
		ReasoningEfforts:      []string{"", "low", "medium", "high", "xhigh", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/hy4", Name: "OpenCode Go · Hy4", ContextWindow: 983_040,
		ReasoningEfforts: []string{"", "none", "high"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
		},
	},
	{
		URI: "opencode-go/hy4-flash", Name: "OpenCode Go · Hy4.1 Flash", ContextWindow: 983_040,
		ReasoningEfforts: []string{"", "none", "high"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
		},
	},
	// MiniMax M4 and M3.1 Flash use Chat Completions with cross-turn reasoning.
	// https://platform.minimax.io/docs/api-reference/text-openai-api
	{
		URI: "opencode-go/minimax-m4", Name: "OpenCode Go · MiniMax M4", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/minimax-m3.1-flash", Name: "OpenCode Go · MiniMax M3.1 Flash", ContextWindow: 1_000_000,
		ReasoningEfforts: []string{"", "low", "medium", "high", "xhigh", "max"},
		ChatTraits: &chatcompletions.RouteTraits{
			ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
			ReasoningReplay: chatcompletions.ReasoningReplayAllTurns,
		},
	},
	{
		URI: "opencode-go/minimax-m3", Name: "OpenCode Go · MiniMax M3", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 131_072, ReasoningEfforts: []string{""},
	},
	{
		URI: "opencode-go/qwen4-max", Name: "OpenCode Go · Qwen4 Max", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 262_144, ReasoningEfforts: []string{"", "low", "high", "xhigh"},
	},
	{
		URI: "opencode-go/qwen3.8-max", Name: "OpenCode Go · Qwen3.8 Max", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 131_072, ReasoningEfforts: []string{"", "low", "medium", "xhigh"},
	},
	{
		URI: "opencode-go/qwen3.8-flash", Name: "OpenCode Go · Qwen3.8 Flash", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 131_072, ReasoningEfforts: []string{"", "low", "medium", "xhigh"},
	},
	{
		URI: "opencode-go/qwen3.7-plus", Name: "OpenCode Go · Qwen3.7 Plus", API: AnthropicMessages,
		ContextWindow: 1_000_000, MaxOutputTokens: 65_536, ReasoningEfforts: []string{""},
	},
}

func Resolve(uri, reasoningEffort string, overrides Overrides, enrichment Enrichment) (Route, error) {
	provider, model, err := ParseURI(uri)
	if err != nil {
		return Route{}, err
	}
	providerDescription, err := overrides.Registry.Provider(provider)
	if err != nil {
		return Route{}, err
	}
	overrideURL := strings.TrimSpace(overrides.BaseURL)
	if provider == "openai-codex" && (overrideURL != "" || overrides.RequestEncoding != "" || (overrides.API != "" && overrides.API != Responses)) {
		return Route{}, fmt.Errorf("openai-codex requires the ChatGPT Codex endpoint, Responses API, and built-in request encoding")
	}
	if err := overrides.RequestEncoding.Validate(); err != nil {
		return Route{}, err
	}
	if overrides.ContextWindow < 0 {
		return Route{}, fmt.Errorf("model context window cannot be negative")
	}
	if enrichment.ContextWindow < 0 || (enrichment.ContextWindowEstimated && enrichment.ContextWindow == 0) {
		return Route{}, fmt.Errorf("invalid model context enrichment")
	}

	nativeDeclaration, nativeDeclared := CatalogSpec(uri)
	declaration, _ := overrides.Registry.CatalogSpec(uri)
	configuredModel, _ := overrides.Registry.modelConfig(uri)
	defaults := defaultModelSpec(provider)
	customEndpoint := overrideURL != "" || providerDescription.CustomEndpoint
	configuredAPI := overrides.Registry.configuredAPI(uri)
	if providerDescription.RequireDeclaredModel && !nativeDeclared && overrides.API == "" && configuredAPI == "" {
		return Route{}, &modelapi.APIRequiredError{URI: uri}
	}
	api := providerDescription.DefaultAPI
	if declaration.API != "" {
		api = declaration.API
	}
	declaredAPI := api
	if nativeDeclared {
		originalProvider, _ := Provider(provider)
		declaredAPI = originalProvider.DefaultAPI
		if nativeDeclaration.API != "" {
			declaredAPI = nativeDeclaration.API
		}
	}
	if configuredAPI != "" {
		api = configuredAPI
	}
	compatibility := Unverified
	if nativeDeclared && api == declaredAPI {
		compatibility = Supported
		if declaration.Compatibility != "" {
			compatibility = declaration.Compatibility
		}
	}
	if overrides.API != "" {
		if !KnownAPI(overrides.API) {
			return Route{}, fmt.Errorf("unsupported model API %q", overrides.API)
		}
		// An explicit protocol makes compatibility unverified. Protocol-specific
		// route facts below are retained only when it still matches the reviewed
		// adapter.
		compatibility = Unverified
		api = overrides.API
	} else if configuredAPI != "" {
		compatibility = Unverified
	} else if compatibility == Unsupported {
		return Route{}, unsupportedModelRouteError(uri, api)
	}
	if !KnownAPI(api) {
		return Route{}, fmt.Errorf("unsupported model API %q", api)
	}

	usesReviewedProtocol := nativeDeclared && api == declaredAPI
	// A gateway for a catalog model inherits its route when it speaks the
	// catalog protocol. Other models and protocols at a custom URL stay generic.
	genericEndpoint := customEndpoint && !usesReviewedProtocol
	reasoningEfforts := defaults.ReasoningEfforts
	if configuredModel.ReasoningEfforts != nil || (usesReviewedProtocol && declaration.ReasoningEfforts != nil) {
		reasoningEfforts = declaration.ReasoningEfforts
	}
	var supportedEfforts []string
	if usesReviewedProtocol {
		supportedEfforts = declaration.ReasoningEfforts
	}
	reasoningEfforts = append([]string(nil), reasoningEfforts...)
	reasoningEffort, err = normalizeReasoningEffortForRoute(uri, reasoningEffort, supportedEfforts)
	if err != nil {
		return Route{}, err
	}

	traits := *defaults.ChatTraits
	if usesReviewedProtocol && declaration.ChatTraits != nil {
		traits = *declaration.ChatTraits
	}
	responsesTraits := *defaults.ResponsesTraits
	if usesReviewedProtocol && declaration.ResponsesTraits != nil {
		responsesTraits = *declaration.ResponsesTraits
	}
	if genericEndpoint {
		traits.PromptCacheKey = false
		traits.ReasoningReplay = ""
		responsesTraits = responsemodel.RouteTraits{}
	}
	baseURL := providerDescription.APIBaseURLs[api]
	if baseURL == "" {
		baseURL = providerDescription.BaseURL
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	header := providerDescription.Header.Clone()
	requestEncoding := providerDescription.RequestEncoding
	if overrideURL != "" {
		if endpoint := strings.TrimRight(overrideURL, "/"); endpoint != baseURL {
			baseURL = endpoint
			requestEncoding = ""
		}
	}
	if overrides.RequestEncoding != "" {
		requestEncoding = overrides.RequestEncoding
	}
	if customEndpoint {
		header = nil
		compatibility = Unverified
	}
	imageInputUnsupported := declaration.ImageInputUnsupported && !genericEndpoint
	if configuredModel.ImageInput != nil {
		imageInputUnsupported = !*configuredModel.ImageInput
	}
	maxOutputTokens := 0
	if usesReviewedProtocol && api == AnthropicMessages {
		maxOutputTokens = declaration.MaxOutputTokens
	}
	if configuredModel.MaxOutputTokens != nil {
		maxOutputTokens = *configuredModel.MaxOutputTokens
	}
	dropMismatchedThinking := api == AnthropicMessages && usesReviewedProtocol && declaration.DropMismatchedThinking

	contextWindow, contextEstimated := 0, false
	switch {
	case overrides.ContextWindow > 0:
		contextWindow = overrides.ContextWindow
	case configuredModel.ContextWindow != nil:
		contextWindow = *configuredModel.ContextWindow
	case !genericEndpoint && declaration.ContextWindow > 0:
		contextWindow = declaration.ContextWindow
	case !customEndpoint && enrichment.ContextWindow > 0:
		contextWindow = enrichment.ContextWindow
		contextEstimated = enrichment.ContextWindowEstimated
	default:
		contextWindow, contextEstimated = FallbackContextWindow, true
	}

	threshold := defaultCompactionThreshold(model)
	if configuredModel.CompactionThreshold != nil {
		threshold = *configuredModel.CompactionThreshold
	}
	apiModel := strings.TrimSpace(declaration.APIModel)
	if apiModel == "" {
		apiModel = model
		if provider == "openrouter" {
			apiModel = canonicalOpenRouterModelID(model)
		}
	}
	route := Route{
		URI: provider + "/" + model, Provider: provider, Model: model, APIModel: apiModel, API: api,
		BaseURL: baseURL, Header: header, Credentialless: providerDescription.Credentialless,
		CustomEndpoint: customEndpoint, ImageInputUnsupported: imageInputUnsupported,
		ContextWindow: contextWindow, ContextWindowEstimated: contextEstimated,
		CompactionThreshold:    threshold,
		MaxOutputTokens:        maxOutputTokens,
		DropMismatchedThinking: dropMismatchedThinking,
		ReasoningEffort:        reasoningEffort, ReasoningEfforts: reasoningEfforts,
		ChatTraits: traits, ResponsesTraits: responsesTraits,
		Compatibility: compatibility, RequestEncoding: requestEncoding,
	}
	environment := overrides.Registry.ProviderEnvironment(provider)
	route.CredentialEnvironment = &environment
	_, route.CredentialRequired = overrides.Registry.definition(provider)
	route.CredentialRequired = route.CredentialRequired && overrideURL == ""
	route.AuthNone = providerDescription.AuthNone
	if provider == "openrouter" {
		route.ResponseProfile = modelapi.ResponseProfileOpenRouter
	}
	route.ProviderStateContract = route.StateContract()
	return route, nil
}

// Gateways may add a namespace and a :variant. Match the base ID only
// for the working budget, keeping route settings and overrides exact.
func defaultCompactionThreshold(modelID string) int {
	id, _, _ := strings.Cut(modelID[strings.LastIndexByte(modelID, '/')+1:], ":")
	switch strings.ToLower(id) {
	case "gpt-6-astra", "gpt-6.2-astra", "gpt-6.3-astra":
		return 245_000
	case "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp",
		"deepseek-v4.1-flash", "deepseek-v4.1-flash-fast", "deepseek-v4-pro":
		return 750_000
	default:
		return 400_000
	}
}

// StateContract returns the adapter's replay contract for the selected
// protocol and traits.
func (route Route) StateContract() modelapi.ProviderStateContract {
	switch route.API {
	case ChatCompletions:
		return route.ChatTraits.ProviderStateContract()
	case Responses:
		return route.ResponsesTraits.ProviderStateContract()
	case AnthropicMessages:
		return anthropic.ProviderStateContract
	case Gemini:
		return google.ProviderStateContract
	default:
		return ""
	}
}

func unsupportedModelRouteError(uri string, api API) error {
	if !KnownAPI(api) {
		return fmt.Errorf(
			"model route %q is unsupported: it requires model API %q, which is not implemented",
			strings.TrimSpace(uri), api,
		)
	}
	return fmt.Errorf("model route %q is unsupported by Skot", strings.TrimSpace(uri))
}

func defaultModelSpec(provider string) Spec {
	traits := chatcompletions.RouteTraits{
		ReasoningEffort: chatcompletions.ReasoningEffortTopLevel,
		ReasoningReplay: chatcompletions.ReasoningReplayCurrentTurn,
	}
	// The provider validates efforts when the model has no declared list.
	efforts := []string{DefaultReasoningEffort, "high"}
	switch provider {
	case "deepseek":
		traits.ReasoningReplay = chatcompletions.ReasoningReplayAllTurns
	case "openrouter":
		traits.ReasoningEffort = chatcompletions.ReasoningEffortNested
	case "openai":
		traits.PromptCacheKey = true
		traits.UseMaxCompletionTokens = true
	case "ollama":
		efforts = []string{DefaultReasoningEffort}
	}
	responsesTraits := responsemodel.RouteTraits{}
	switch provider {
	case "openai":
		responsesTraits = responsemodel.RouteTraits{DeveloperInstructions: true}
	case "openai-codex":
		responsesTraits = responsemodel.RouteTraits{
			ReasoningSummary:   responsemodel.ReasoningSummaryAuto,
			EncryptedReasoning: true, PromptCacheKey: true, DeveloperInstructions: true, RequireInstructions: true,
			// ChatGPT plan usage rejects max_output_tokens.
			// https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations
			OutputLimitUnsupported: true,
		}
	}
	return Spec{ReasoningEfforts: efforts, ChatTraits: &traits, ResponsesTraits: &responsesTraits}
}

func CatalogSpec(uri string) (Spec, bool) {
	normalized := canonicalCatalogURI(uri)
	for _, spec := range Catalog {
		if normalized == strings.ToLower(spec.URI) {
			spec.URI = strings.TrimSpace(uri)
			spec.ReasoningEfforts = append([]string(nil), spec.ReasoningEfforts...)
			if spec.ChatTraits != nil {
				traits := *spec.ChatTraits
				spec.ChatTraits = &traits
			}
			if spec.ResponsesTraits != nil {
				traits := *spec.ResponsesTraits
				spec.ResponsesTraits = &traits
			}
			return spec, true
		}
	}
	return Spec{}, false
}

func canonicalCatalogURI(uri string) string {
	normalized := strings.ToLower(strings.TrimSpace(uri))
	switch normalized {
	case "deepseek/deepseek-v4-flash", "deepseek/deepseek-v4-flash-vision-exp":
		// DeepSeek serves these retired model IDs with V4.1 Flash. Preserve saved
		// selections while applying the current model's image and reasoning support.
		// https://api-docs.deepseek.com/quick_start/pricing/
		normalized = "deepseek/deepseek-flash"
	case "opencode-go/deepseek-flash":
		// Go still accepts the original ID used by saved selections.
		normalized = "opencode-go/deepseek-v4.1-flash"
	}
	return normalized
}

func canonicalOpenRouterModelID(modelID string) string {
	modelID = strings.TrimSpace(modelID)
	if strings.EqualFold(modelID, "free") {
		return "openrouter/free"
	}
	return modelID
}
