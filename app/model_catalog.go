package app

import (
	"fmt"
	"strings"

	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/internal/state"
)

func knownModelSelections(store *state.InteractiveStore, current, currentAPI string, registry *modelconfig.Registry) []state.ModelPreference {
	var settings state.InteractiveSettings
	if store != nil {
		settings, _ = store.Settings()
	}
	selections := make([]state.ModelPreference, 0, len(modelconfig.Catalog)+len(settings.ModelHistory)+2)
	seen := make(map[string]struct{}, cap(selections))
	add := func(selection state.ModelPreference) {
		selection.Model = strings.TrimSpace(selection.Model)
		key := modelconfig.ModelKey(selection.Model)
		if key == "" {
			return
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		selections = append(selections, selection)
	}
	add(state.ModelPreference{Model: current, ModelAPI: currentAPI})
	workspace := settings.Workspace
	add(state.ModelPreference{
		Model: workspace.Model, ReasoningEffort: workspace.ReasoningEffort,
		ModelAPI: workspace.ModelAPI, ContextWindow: workspace.ContextWindow,
	})
	for _, selection := range settings.ModelHistory {
		add(selection)
	}
	for _, spec := range registry.Models() {
		add(state.ModelPreference{Model: spec.URI})
	}
	return selections
}

func modelChoices(store *state.InteractiveStore, current, currentAPI string, overrides modelconfig.Overrides) []ModelChoice {
	choices := make([]ModelChoice, 0, len(modelconfig.Catalog)+4)
	for _, selection := range knownModelSelections(store, current, currentAPI, overrides.Registry) {
		uri := selection.Model
		declaration, _ := overrides.Registry.CatalogSpec(uri)
		selected := overrides.WithSelection(uri, selection.ModelAPI, selection.ContextWindow)
		explicitProtocol := selected.API != "" && overrides.API == ""
		route, err := modelconfig.Resolve(uri, "", selected, modelconfig.Enrichment{})
		if err != nil {
			api := declaration.API
			if api == "" {
				if provider, _, parseErr := modelconfig.ParseURI(uri); parseErr == nil {
					if providerSpec, providerErr := overrides.Registry.Provider(provider); providerErr == nil {
						api = providerSpec.DefaultAPI
					}
				}
			}
			contextEstimated := declaration.ContextWindow <= 0
			choices = append(choices, ModelChoice{
				URI: uri, Name: declaration.Name, Protocol: string(api),
				ContextWindow: declaration.ContextWindow, ContextWindowEstimated: contextEstimated,
				ReasoningEfforts: append([]string(nil), declaration.ReasoningEfforts...),
				Unavailable:      true, UnavailableReason: err.Error(),
			})
			continue
		}
		if !modelconfig.KnownAPI(route.API) {
			choices = append(choices, ModelChoice{
				URI: uri, Name: declaration.Name, Protocol: string(route.API),
				ContextWindow: route.ContextWindow, ContextWindowEstimated: route.ContextWindowEstimated,
				ReasoningEfforts: append([]string(nil), route.ReasoningEfforts...), Unavailable: true,
				UnavailableReason: fmt.Sprintf("model API %q is not implemented", route.API),
			})
			continue
		}
		var savedEffort string
		if selection.ReasoningEffort != nil {
			savedEffort = *selection.ReasoningEffort
		}
		choices = append(choices, ModelChoice{
			URI: uri, Name: declaration.Name, Protocol: string(route.API),
			ProtocolExplicit: explicitProtocol,
			ContextWindow:    route.ContextWindow, ContextWindowEstimated: route.ContextWindowEstimated,
			ReasoningEfforts: append([]string(nil), route.ReasoningEfforts...),
			SavedEffort:      savedEffort,
		})
	}
	return choices
}
