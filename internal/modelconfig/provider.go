package modelconfig

import (
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/levmv/skot/internal/codexauth"
	"github.com/levmv/skot/model/transport"
)

type ProviderSpec struct {
	BaseURL string
	// APIBaseURLs selects a protocol-specific endpoint after API overrides.
	// An explicit base URL replaces these defaults for every protocol.
	APIBaseURLs          map[API]string
	Header               http.Header
	Credentialless       bool
	AuthNone             bool
	CustomEndpoint       bool
	DefaultAPI           API
	RequireDeclaredModel bool
	// Enable compression by default only for endpoints verified to decode it.
	// Codex decodes gzip and zstd, and its official client sends zstd. DeepSeek,
	// OpenRouter, and OpenCode Go reject a compressed body with an ordinary 400
	// rather than 415 and do not advertise Accept-Encoding, so there is nothing
	// to negotiate.
	RequestEncoding transport.RequestEncoding
}

// A single base URL also replaces any protocol-specific endpoints.
func (spec ProviderSpec) usesBaseURL(baseURL string) bool {
	return len(spec.APIBaseURLs) == 0 && strings.TrimRight(spec.BaseURL, "/") == strings.TrimRight(baseURL, "/")
}

type API string

const (
	ChatCompletions   API = "chat_completions"
	Responses         API = "responses"
	AnthropicMessages API = "anthropic_messages"
	Gemini            API = "gemini"
)

var Providers = map[string]ProviderSpec{
	"deepseek": {BaseURL: "https://api.deepseek.com/v1", DefaultAPI: ChatCompletions},
	"anthropic": {
		BaseURL: "https://api.anthropic.com/v1", DefaultAPI: AnthropicMessages,
	},
	"openrouter": {
		BaseURL:    "https://openrouter.ai/api/v1",
		DefaultAPI: ChatCompletions,
		Header: http.Header{
			"HTTP-Referer": []string{"https://github.com/levmv/skot"},
			"X-Title":      []string{"Skot"},
		},
	},
	"openai":           {BaseURL: "https://api.openai.com/v1", DefaultAPI: ChatCompletions},
	"google":           {BaseURL: "https://generativelanguage.googleapis.com/v1beta", DefaultAPI: Gemini},
	codexauth.Provider: {BaseURL: codexauth.BaseURL, DefaultAPI: Responses, RequestEncoding: transport.RequestEncodingZstd},
	"opencode-go": {
		BaseURL: "https://opencode.ai/inference/go/openai/v1", DefaultAPI: ChatCompletions,
		APIBaseURLs: map[API]string{
			AnthropicMessages: "https://opencode.ai/inference/go/anthropic/v1",
			Gemini:            "https://opencode.ai/inference/go/google/v1beta",
		},
		RequireDeclaredModel: true,
	},
	"ollama": {BaseURL: "http://localhost:11434/v1", Credentialless: true, DefaultAPI: ChatCompletions},
}

func ParseURI(value string) (string, string, error) {
	provider, model, ok := strings.Cut(strings.TrimSpace(value), "/")
	provider = strings.ToLower(strings.TrimSpace(provider))
	model = strings.TrimSpace(model)
	if !ok || provider == "" || model == "" {
		return "", "", fmt.Errorf("invalid model %q; expected provider/model", value)
	}
	return provider, model, nil
}

// ModelKey preserves opaque API IDs. Only reviewed native IDs retain Skot's
// historical case-insensitive matching.
func ModelKey(uri string) string {
	provider, id, err := ParseURI(uri)
	if err != nil {
		return ""
	}
	if _, known := CatalogSpec(uri); known {
		id = strings.ToLower(id)
	}
	return provider + "/" + id
}

func SameModelURI(first, second string) bool {
	key := ModelKey(first)
	return key != "" && key == ModelKey(second)
}

func Provider(provider string) (ProviderSpec, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	spec, exists := Providers[provider]
	if !exists {
		return ProviderSpec{}, fmt.Errorf("unsupported model provider %q", provider)
	}
	spec.Header = spec.Header.Clone()
	spec.APIBaseURLs = maps.Clone(spec.APIBaseURLs)
	return spec, nil
}

func ParseAPI(value string) (API, error) {
	api := API(strings.ToLower(strings.TrimSpace(value)))
	if api == "" || KnownAPI(api) {
		return api, nil
	}
	return "", fmt.Errorf("unsupported model API %q; expected %s, %s, %s, or %s", strings.TrimSpace(value),
		ChatCompletions, Responses, AnthropicMessages, Gemini)
}

func KnownAPI(api API) bool {
	switch api {
	case ChatCompletions, Responses, AnthropicMessages, Gemini:
		return true
	default:
		return false
	}
}

// APIFromBackendID recovers the protocol a built backend speaks. Backend
// identifiers are protocol-prefixed, which makes a session that already ran the
// authority on its own route.
func APIFromBackendID(backendID string) API {
	protocol, _, ok := strings.Cut(strings.TrimSpace(backendID), ".")
	if !ok {
		return ""
	}
	if api := API(protocol); KnownAPI(api) {
		return api
	}
	return ""
}
