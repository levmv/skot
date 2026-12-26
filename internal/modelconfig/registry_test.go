package modelconfig

import (
	"slices"
	"testing"

	"github.com/levmv/skot/internal/state"
	"github.com/levmv/skot/model/transport"
)

func TestRegistryOverlaysOnlySpecifiedFields(t *testing.T) {
	const uri = "deepseek/deepseek-flash"
	native, _ := Resolve(uri, "", Overrides{}, Enrichment{})
	first := map[string]state.ProviderConfig{"deepseek": {Models: map[string]state.ModelConfig{
		"deepseek-flash": {Name: new("My Flash"), ContextWindow: new(500_000)},
	}}}
	second := map[string]state.ProviderConfig{"deepseek": {Models: map[string]state.ModelConfig{
		"deepseek-flash": {ContextWindow: new(700_000), ImageInput: new(false)},
	}}}
	registry, err := NewRegistry(first, second)
	if err != nil {
		t.Fatal(err)
	}
	// Construction owns the definitions, just as separate applications own their settings.
	*second["deepseek"].Models["deepseek-flash"].ContextWindow = 1
	overrides := (Overrides{Registry: registry}).WithSelection(uri, "responses", 100_000)
	route, err := Resolve(uri, "", overrides, Enrichment{})
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindow != 700_000 || !route.ImageInputUnsupported || route.API != native.API ||
		route.BaseURL != native.BaseURL || !slices.Equal(route.ReasoningEfforts, native.ReasoningEfforts) {
		t.Fatalf("partial override lost inherited fields: %+v", route)
	}
	spec, _ := registry.CatalogSpec(uri)
	if spec.Name != "My Flash" {
		t.Fatalf("earlier layer's name lost: %+v", spec)
	}
	other, _ := Resolve(uri, "", Overrides{}, Enrichment{})
	if other.ContextWindow != native.ContextWindow || other.ImageInputUnsupported != native.ImageInputUnsupported {
		t.Fatal("configuration changed the built-in catalog")
	}
	explicit := Overrides{Registry: registry, API: Responses, ContextWindow: 800_000}.WithSelection(uri, "chat_completions", 200_000)
	route, err = Resolve(uri, "", explicit, Enrichment{})
	if err != nil || route.API != Responses || route.ContextWindow != 800_000 {
		t.Fatalf("explicit invocation must win: %+v, %v", route, err)
	}
}

func TestCompactionThresholdFollowsModelIDAcrossProviders(t *testing.T) {
	registry, err := NewRegistry(map[string]state.ProviderConfig{
		"router": {
			BaseURL: new("https://router.example/v1"), API: new("chat_completions"),
			Models: map[string]state.ModelConfig{
				"gpt-6.3-astra": {CompactionThreshold: new(320_000)},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for uri, want := range map[string]int{
		"openai-codex/gpt-6.3-astra":  245_000,
		"router/openai/gpt-6.3-astra": 245_000,
		"router/gpt-6.3-astra:nitro":  245_000,
		"router/gpt-6.3-astra":        320_000,
		"router/deepseek-v4-pro":      750_000,
		"router/other":                400_000,
	} {
		route, err := Resolve(uri, "", Overrides{Registry: registry}, Enrichment{})
		if err != nil || route.CompactionThreshold != want {
			t.Errorf("%s threshold = %d, %v, want %d", uri, route.CompactionThreshold, err, want)
		}
	}
}

func TestRegistryRequiresUsableProviderDefinitions(t *testing.T) {
	for _, test := range []struct {
		name      string
		providers map[string]state.ProviderConfig
	}{
		{"missing endpoint", map[string]state.ProviderConfig{"router": {API: new("chat_completions")}}},
		{"missing protocol", map[string]state.ProviderConfig{"router": {BaseURL: new("https://router.example/v1")}}},
		{"invalid context", map[string]state.ProviderConfig{"openai": {Models: map[string]state.ModelConfig{"test": {ContextWindow: new(0)}}}}},
		{"invalid compaction threshold", map[string]state.ProviderConfig{"openai": {Models: map[string]state.ModelConfig{"test": {CompactionThreshold: new(0)}}}}},
		{"unknown request encoding", map[string]state.ProviderConfig{"openai": {RequestEncoding: new("br")}}},
		{"tool service name", map[string]state.ProviderConfig{"keenable": {BaseURL: new("https://router.example/v1"), API: new("responses")}}},
		{"OAuth endpoint", map[string]state.ProviderConfig{"openai-codex": {BaseURL: new("https://router.example/v1")}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewRegistry(test.providers); err == nil {
				t.Fatal("accepted unusable provider configuration")
			}
		})
	}
}

func TestProtocolEndpointsRespectAPIAndBaseURLOverrides(t *testing.T) {
	for _, test := range []struct {
		name      string
		provider  state.ProviderConfig
		overrides Overrides
		wantAPI   API
		wantURL   string
	}{
		{
			name: "declared protocol", wantAPI: AnthropicMessages,
			wantURL: "https://opencode.ai/inference/go/anthropic/v1",
		},
		{
			name: "invocation protocol", overrides: Overrides{API: Responses}, wantAPI: Responses,
			wantURL: "https://opencode.ai/inference/go/openai/v1",
		},
		{
			name: "configured provider protocol", provider: state.ProviderConfig{API: new("gemini")}, wantAPI: Gemini,
			wantURL: "https://opencode.ai/inference/go/google/v1beta",
		},
		{
			name: "configured model protocol",
			provider: state.ProviderConfig{Models: map[string]state.ModelConfig{
				"claude-haiku-5-5": {API: new("gemini")},
			}},
			wantAPI: Gemini, wantURL: "https://opencode.ai/inference/go/google/v1beta",
		},
		{
			name: "configured endpoint", provider: state.ProviderConfig{BaseURL: new("https://gateway.example/v1/")},
			wantAPI: AnthropicMessages, wantURL: "https://gateway.example/v1",
		},
		{
			name:     "explicit default endpoint also wins",
			provider: state.ProviderConfig{BaseURL: new("https://opencode.ai/inference/go/openai/v1")},
			wantAPI:  AnthropicMessages, wantURL: "https://opencode.ai/inference/go/openai/v1",
		},
		{
			name: "invocation endpoint", overrides: Overrides{BaseURL: "https://invocation.example/v1/"},
			wantAPI: AnthropicMessages, wantURL: "https://invocation.example/v1",
		},
		{
			name:      "invocation overrides configuration",
			provider:  state.ProviderConfig{BaseURL: new("https://gateway.example/v1"), API: new("gemini")},
			overrides: Overrides{BaseURL: "https://invocation.example/v1", API: Responses},
			wantAPI:   Responses, wantURL: "https://invocation.example/v1",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := NewRegistry(map[string]state.ProviderConfig{"opencode-go": test.provider})
			if err != nil {
				t.Fatal(err)
			}
			test.overrides.Registry = registry
			route, err := Resolve("opencode-go/claude-haiku-5-5", "", test.overrides, Enrichment{})
			if err != nil {
				t.Fatal(err)
			}
			if route.API != test.wantAPI || route.BaseURL != test.wantURL {
				t.Fatalf("route uses %s at %s, want %s at %s", route.API, route.BaseURL, test.wantAPI, test.wantURL)
			}
		})
	}
}

func TestRequestEncodingFollowsConfiguredEndpoint(t *testing.T) {
	const gateway = "https://gateway.example/v1"
	const other = "https://other.example/v1"
	for _, test := range []struct {
		name      string
		patch     state.ProviderConfig
		overrides Overrides
		want      transport.RequestEncoding
	}{
		{name: "configured gateway", want: transport.RequestEncodingGzip},
		{name: "same invocation URL", overrides: Overrides{BaseURL: gateway + "/"}, want: transport.RequestEncodingGzip},
		{name: "different invocation URL", overrides: Overrides{BaseURL: other}},
		{name: "different configured URL", patch: state.ProviderConfig{BaseURL: new(other)}},
		{name: "disable compression", patch: state.ProviderConfig{RequestEncoding: new("")}},
		{name: "explicit compression at new URL", overrides: Overrides{BaseURL: other, RequestEncoding: transport.RequestEncodingZstd}, want: transport.RequestEncodingZstd},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := NewRegistry(
				map[string]state.ProviderConfig{"openai": {BaseURL: new(gateway), RequestEncoding: new("gzip")}},
				map[string]state.ProviderConfig{"openai": test.patch},
			)
			if err != nil {
				t.Fatal(err)
			}
			test.overrides.Registry = registry
			route, err := Resolve("openai/gpt-6.2-sol", "", test.overrides, Enrichment{})
			if err != nil {
				t.Fatal(err)
			}
			if route.RequestEncoding != test.want {
				t.Errorf("Content-Encoding at %s = %q, want %q", route.BaseURL, route.RequestEncoding, test.want)
			}
		})
	}
}

func TestResponsesDeveloperInstructionsAreScopedToOpenAIRoutes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		uri       string
		overrides Overrides
		want      bool
	}{
		{name: "native openai gpt-6.2", uri: "openai/gpt-6.2-sol", want: true},
		{name: "undeclared openai responses", uri: "openai/gpt-6.3", overrides: Overrides{API: Responses}, want: true},
		{name: "openai-codex", uri: "openai-codex/gpt-6.2-sol", want: true},
		{name: "OpenAI catalog model through a gateway", uri: "openai/gpt-6.2-sol", overrides: Overrides{BaseURL: "https://gateway.example/v1"}, want: true},
		{name: "undeclared model at a custom endpoint", uri: "openai/custom", overrides: Overrides{API: Responses, BaseURL: "https://gateway.example/v1"}, want: false},
		{name: "ollama responses keeps top-level instructions", uri: "ollama/qwen3.5", overrides: Overrides{API: Responses}, want: false},
		{name: "opencode-go non-OpenAI responses", uri: "opencode-go/grok-4.7", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route, err := Resolve(tc.uri, "", tc.overrides, Enrichment{})
			if err != nil {
				t.Fatal(err)
			}
			if route.ResponsesTraits.DeveloperInstructions != tc.want {
				t.Fatalf("DeveloperInstructions = %v, want %v", route.ResponsesTraits.DeveloperInstructions, tc.want)
			}
		})
	}
}
