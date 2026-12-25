package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/internal/state"
	"github.com/levmv/skot/model/chatcompletions"
)

func TestKnownModelURIsPreferCurrentWorkspaceAndRecentBeforeCatalog(t *testing.T) {
	home := t.TempDir()
	if _, err := state.Open(home); err != nil {
		t.Fatal(err)
	}
	store, err := state.OpenInteractive(home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelSelection("openrouter/recent-model", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelSelection("deepseek/saved-model", "high", ""); err != nil {
		t.Fatal(err)
	}
	models := knownModelURIList(knownModelSelections(store, "openai/current-model", "", nil))
	wantPrefix := []string{"openai/current-model", "deepseek/saved-model", "openrouter/recent-model"}
	if len(models) < len(wantPrefix) || !slices.Equal(models[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("models = %#v", models)
	}
	for _, required := range []string{DefaultModelURI, "opencode-go/deepseek-v4.1-flash", "openrouter/free"} {
		if !slices.Contains(models, required) {
			t.Fatalf("catalog model %q is missing from %#v", required, models)
		}
	}
}

func TestResolveModelRouteAppliesReviewedFactsAndExplicitOverrides(t *testing.T) {
	route, err := modelconfig.Resolve("deepseek/deepseek-v4-pro", "high", modelconfig.Overrides{}, modelconfig.Enrichment{})
	if err != nil {
		t.Fatal(err)
	}
	if route.API != modelconfig.ChatCompletions || route.ContextWindow != 1_000_000 || route.ContextWindowEstimated ||
		!route.ImageInputUnsupported ||
		route.Compatibility != modelconfig.Supported || route.ChatTraits.ReasoningReplay != chatcompletions.ReasoningReplayAllTurns ||
		route.ProviderStateContract == "" {
		t.Fatalf("resolved route = %#v", route)
	}

	overridden, err := modelconfig.Resolve("deepseek/deepseek-v4-pro", "high", modelconfig.Overrides{
		BaseURL: "https://gateway.example/v1", API: modelconfig.Responses,
	}, modelconfig.Enrichment{ContextWindow: 2_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if overridden.API != modelconfig.Responses || overridden.BaseURL != "https://gateway.example/v1" ||
		overridden.ContextWindow != modelconfig.FallbackContextWindow || !overridden.ContextWindowEstimated ||
		overridden.ImageInputUnsupported ||
		overridden.Compatibility != modelconfig.Unverified || overridden.ChatTraits.PromptCacheKey ||
		overridden.ProviderStateContract != "responses.manual_history.v1" {
		t.Fatalf("overridden route = %#v", overridden)
	}

	explicitContext, err := modelconfig.Resolve("deepseek/deepseek-v4-pro", "", modelconfig.Overrides{
		BaseURL: "https://gateway.example/v1", ContextWindow: 64_000,
	}, modelconfig.Enrichment{})
	if err != nil {
		t.Fatal(err)
	}
	if explicitContext.API != modelconfig.ChatCompletions || explicitContext.ContextWindow != 64_000 || explicitContext.ContextWindowEstimated ||
		explicitContext.ImageInputUnsupported != route.ImageInputUnsupported ||
		explicitContext.ChatTraits != route.ChatTraits || explicitContext.ProviderStateContract != route.ProviderStateContract {
		t.Fatalf("explicit context route = %#v", explicitContext)
	}
	optimistic, err := modelconfig.Resolve("deepseek/future-model", "", modelconfig.Overrides{}, modelconfig.Enrichment{})
	if err != nil {
		t.Fatal(err)
	}
	if optimistic.ImageInputUnsupported {
		t.Fatalf("undeclared route lost optimistic image delivery: %#v", optimistic)
	}
	strictGateway, err := modelconfig.Resolve("openai/example-model", "", modelconfig.Overrides{BaseURL: "https://gateway.example/v1"}, modelconfig.Enrichment{})
	if err != nil {
		t.Fatal(err)
	}
	if strictGateway.API != modelconfig.ChatCompletions || strictGateway.ChatTraits.PromptCacheKey {
		t.Fatalf("strict gateway route = %#v", strictGateway)
	}
}

func TestActivateOpenRouterRouteEnrichesAndPureResolutionPreservesProtocol(t *testing.T) {
	original := modelconfig.Catalog
	modelconfig.Catalog = append(append([]modelconfig.Spec(nil), original...), modelconfig.Spec{
		URI: "openrouter/moonshotai/kimi-k3",
	})
	t.Cleanup(func() { modelconfig.Catalog = original })

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/model/moonshotai/kimi-k3" {
			t.Errorf("metadata path = %q", request.URL.Path)
		}
		fmt.Fprint(writer, `{"data":{"context_length":1048576}}`)
	}))
	defer server.Close()
	lookup := func(ctx context.Context, modelID string) (int, error) {
		return modelconfig.FetchOpenRouterContextWindow(ctx, server.Client(), server.URL, modelID)
	}
	route, err := modelconfig.Activate(context.Background(), "openrouter/moonshotai/kimi-k3", "", modelconfig.Overrides{}, nil, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindow != 1_048_576 || route.ContextWindowEstimated || route.API != modelconfig.ChatCompletions {
		t.Fatalf("activated route = %#v", route)
	}
	modelconfig.Catalog[len(modelconfig.Catalog)-1].API = modelconfig.Responses
	resolved, err := modelconfig.Resolve("openrouter/moonshotai/kimi-k3", "", modelconfig.Overrides{}, modelconfig.Enrichment{ContextWindow: 1_048_576})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ContextWindow != 1_048_576 || resolved.API != modelconfig.Responses {
		t.Fatalf("resolved enriched route = %#v", resolved)
	}
}

func TestActivateOpenRouterRouteWithoutLookupStaysOffline(t *testing.T) {
	original := modelconfig.OpenRouterMetadataClient
	requested := false
	modelconfig.OpenRouterMetadataClient = &http.Client{Transport: appRoundTripFunc(func(*http.Request) (*http.Response, error) {
		requested = true
		return nil, errors.New("unexpected metadata request")
	})}
	t.Cleanup(func() { modelconfig.OpenRouterMetadataClient = original })

	route, err := modelconfig.Activate(context.Background(), "openrouter/example/future", "", modelconfig.Overrides{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if requested || route.ContextWindow != modelconfig.FallbackContextWindow || !route.ContextWindowEstimated {
		t.Fatalf("offline route/requested = %#v/%t", route, requested)
	}
}

func TestActivateOpenRouterRouteFallsBackToMatchingSavedContext(t *testing.T) {
	offline := func(context.Context, string) (int, error) { return 0, errors.New("offline") }
	saved := &modelconfig.SavedContextWindow{
		URI: "openrouter/example/future", Endpoint: "https://openrouter.ai/api/v1", Window: 256_000,
	}
	route, err := modelconfig.Activate(context.Background(), "openrouter/example/future", "", modelconfig.Overrides{}, saved, offline)
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindow != 256_000 || route.ContextWindowEstimated {
		t.Fatalf("saved fallback route = %#v", route)
	}

	saved.Endpoint = "https://different.example/v1"
	route, err = modelconfig.Activate(context.Background(), "openrouter/example/future", "", modelconfig.Overrides{}, saved, offline)
	if err != nil {
		t.Fatal(err)
	}
	if route.ContextWindow != modelconfig.FallbackContextWindow || !route.ContextWindowEstimated {
		t.Fatalf("mismatched fallback route = %#v", route)
	}
}

func TestActivateCustomOpenRouterEndpointDoesNotPerformPublicLookup(t *testing.T) {
	lookups := 0
	route, err := modelconfig.Activate(context.Background(), "openrouter/example/future", "", modelconfig.Overrides{
		BaseURL: "https://gateway.example/v1",
	}, nil, func(context.Context, string) (int, error) {
		lookups++
		return 512_000, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if lookups != 0 || route.ContextWindow != modelconfig.FallbackContextWindow || !route.ContextWindowEstimated {
		t.Fatalf("custom route/lookups = %#v/%d", route, lookups)
	}
}

func TestActivateOpenRouterResponsesRouteUsesProtocolIndependentEnrichment(t *testing.T) {
	lookups := 0
	route, err := modelconfig.Activate(context.Background(), "openrouter/example/future", "", modelconfig.Overrides{
		API: modelconfig.Responses,
	}, nil, func(context.Context, string) (int, error) {
		lookups++
		return 512_000, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if lookups != 1 || route.API != modelconfig.Responses || route.ContextWindow != 512_000 || route.ContextWindowEstimated {
		t.Fatalf("route/lookups = %#v/%d", route, lookups)
	}
}

func knownModelURIList(selections []state.ModelPreference) []string {
	models := make([]string, 0, len(selections))
	for _, selection := range selections {
		models = append(models, selection.Model)
	}
	return models
}

func TestKnownModelURIsDeduplicateCaseInsensitively(t *testing.T) {
	models := knownModelURIList(knownModelSelections(nil, "DEEPSEEK/deepseek-flash", "", nil))
	count := 0
	for _, model := range models {
		if model == "DEEPSEEK/deepseek-flash" || model == "deepseek/deepseek-flash" {
			count++
		}
	}
	if count != 1 || models[0] != "DEEPSEEK/deepseek-flash" {
		t.Fatalf("models = %#v", models)
	}
}

func TestModelChoicesExposeEveryCatalogRoute(t *testing.T) {
	choices := modelChoices(nil, "opencode-go/gpt-5.6-luna", "", modelconfig.Overrides{})
	for _, spec := range modelconfig.Catalog {
		choiceIndex := slices.IndexFunc(choices, func(choice ModelChoice) bool { return choice.URI == spec.URI })
		if choiceIndex < 0 {
			t.Errorf("catalog choice %q is missing", spec.URI)
			continue
		}
		choice := choices[choiceIndex]
		wantUnavailable := spec.Compatibility == modelconfig.Unsupported
		if choice.Unavailable != wantUnavailable || choice.Name != spec.Name || choice.Protocol == "" {
			t.Errorf("catalog choice %q = %#v", spec.URI, choice)
		}
	}
}

func TestModelChoicesSurfaceRecentRoutesWhichNoLongerResolve(t *testing.T) {
	choices := modelChoices(nil, "opencode-go/removed-model", "", modelconfig.Overrides{})
	if len(choices) == 0 || choices[0].URI != "opencode-go/removed-model" || !choices[0].Unavailable ||
		!strings.Contains(choices[0].UnavailableReason, "specify its API") {
		t.Fatalf("removed recent choice = %#v", choices)
	}
}

func TestModelChoicesKeepRoutesSelectedWithTheirOwnProtocol(t *testing.T) {
	home := t.TempDir()
	if _, err := state.Open(home); err != nil {
		t.Fatal(err)
	}
	store, err := state.OpenInteractive(home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelSelection("opencode-go/ox-alpha-free", "", "responses"); err != nil {
		t.Fatal(err)
	}
	choices := modelChoices(store, "deepseek/deepseek-v4-flash", "", modelconfig.Overrides{})
	remembered := slices.IndexFunc(choices, func(choice ModelChoice) bool {
		return choice.URI == "opencode-go/ox-alpha-free"
	})
	if remembered < 0 || choices[remembered].Unavailable ||
		choices[remembered].Protocol != "responses" || !choices[remembered].ProtocolExplicit {
		t.Fatalf("remembered protocol choice = %#v", choices)
	}
	// A declared route reports the protocol it was reviewed with, and that fact
	// is not the user's to own.
	declared := slices.IndexFunc(choices, func(choice ModelChoice) bool {
		return choice.URI == "opencode-go/minimax-m3"
	})
	if declared < 0 || choices[declared].Protocol != "anthropic_messages" || choices[declared].ProtocolExplicit {
		t.Fatalf("declared route choice = %#v", choices[declared])
	}
}

func TestModelChoicesApplyGlobalProtocolOverride(t *testing.T) {
	choices := modelChoices(nil, "", "", modelconfig.Overrides{API: modelconfig.Responses})
	wanted := map[string]bool{
		"deepseek/deepseek-flash":  false,
		"opencode-go/gpt-5.6-luna": false,
	}
	for _, choice := range choices {
		if _, exists := wanted[choice.URI]; !exists {
			continue
		}
		if choice.Protocol != "responses" || choice.Unavailable {
			t.Fatalf("overridden choice = %#v", choice)
		}
		wanted[choice.URI] = true
	}
	for uri, found := range wanted {
		if !found {
			t.Fatalf("overridden choice %q is missing", uri)
		}
	}
}
