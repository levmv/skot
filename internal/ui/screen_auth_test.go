package ui

import (
	"context"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	modelapi "github.com/levmv/skot/model"
)

func TestMissingStartupCredentialOpensLoginPicker(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/model",
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "none", Description: "model provider", CredentialURL: "https://example.test/keys"},
			{Name: "openai", Source: "environment override", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	if model.picker.kind != pickerLogin || len(model.picker.items) != 1 || model.picker.items[0].value != "deepseek" {
		t.Fatalf("startup login picker = %#v", model.picker)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if model.picker.active() || model.loginProvider != "deepseek" || model.secret.EchoMode != textinput.EchoPassword {
		t.Fatalf("login editor = picker %#v provider %q echo %v", model.picker, model.loginProvider, model.secret.EchoMode)
	}
	if got := model.transcript.blocks[len(model.transcript.blocks)-1].text; !strings.Contains(got, "input is hidden") || !strings.Contains(got, "https://example.test/keys") {
		t.Fatalf("login prompt = %q", got)
	}
}

func TestUnavailableCurrentModelShowsErrorInsteadOfLoginPicker(t *testing.T) {
	fake := &fakeAgent{
		model: "opencode-go/removed-model",
		modelChoices: []ModelChoice{
			{URI: "opencode-go/removed-model", Unavailable: true},
			{URI: "deepseek/model"},
		},
		providers: []ProviderStatus{
			{Name: "opencode-go", Source: "none", Description: "OpenCode Go subscription"},
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	if model.picker.active() {
		t.Fatalf("unavailable model opened startup picker: %#v", model.picker)
	}
	last := model.transcript.blocks[len(model.transcript.blocks)-1]
	if last.kind != screenBlockError || last.text != `model "opencode-go/removed-model" is unavailable; choose another with /model` {
		t.Fatalf("unavailable model error = %#v", last)
	}
}

func TestLoginSecretNeverEntersTranscriptOrHistory(t *testing.T) {
	fake := &fakeAgent{
		model:     "deepseek/model",
		providers: []ProviderStatus{{Name: "deepseek", Source: "none", Description: "model provider"}},
	}
	model := testScreenModel(t, fake)
	turnCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	model.operation = activeOperation{kind: operationTurn, cancel: cancel}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	model.secret.SetValue("super-secret-key")
	if rendered := strings.Join(model.markedEditorLines(), "\n"); strings.Contains(rendered, "super-secret-key") {
		t.Fatalf("secret rendered in cleartext: %q", rendered)
	}
	model, command := model.submitInput()
	if command == nil {
		t.Fatal("login did not schedule credential storage")
	}
	model, _ = model.update(tea.PasteMsg{Content: "super-secret-key"})
	model, _ = model.update(command())
	if fake.loginProvider != "deepseek" || fake.loginToken != "super-secret-key" || model.loginProvider != "" {
		t.Fatalf("login = provider %q token %q active %q", fake.loginProvider, fake.loginToken, model.loginProvider)
	}
	if model.composer.value() != "" || len(model.composer.history) != 0 || strings.Contains(strings.Join(model.transcript.lines, "\n"), "super-secret-key") {
		t.Fatalf("secret leaked: history=%#v transcript=%q", model.composer.history, model.transcript.lines)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc, BaseCode: tea.KeyEsc})
	if turnCtx.Err() == nil {
		t.Fatal("login lost the active turn's cancellation")
	}
}

func TestLoginAndLogoutRespectCredentialSources(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/model",
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
			{Name: "openai", Source: "environment override", Environment: "OPENAI_API_KEY", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	turnCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	model.operation = activeOperation{kind: operationTurn, cancel: cancel}
	model.composer.setValue("/login openai")
	model, _ = model.submitInput()
	if model.loginProvider != "openai" || model.secret.EchoMode != textinput.EchoPassword {
		t.Fatalf("environment login state = %q / %#v", model.loginProvider, model.transcript.blocks[len(model.transcript.blocks)-1])
	}
	model.secret.SetValue("replacement-key")
	model, command := model.submitInput()
	if command == nil {
		t.Fatal("environment override prevented credential storage")
	}
	model, _ = model.update(command())
	if fake.loginProvider != "openai" || fake.loginToken != "replacement-key" || model.loginProvider != "" {
		t.Fatalf("environment login = provider %q token %q active %q", fake.loginProvider, fake.loginToken, model.loginProvider)
	}
	if notice := model.transcript.blocks[len(model.transcript.blocks)-1].text; !strings.Contains(notice, "API key saved") || !strings.Contains(notice, "still using the key from OPENAI_API_KEY") {
		t.Fatalf("environment login notice = %q", notice)
	}
	model.composer.setValue("/logout")
	model, _ = model.submitInput()
	if model.picker.kind != pickerLogout || len(model.picker.items) != 1 || model.picker.items[0].value != "deepseek" {
		t.Fatalf("logout picker = %#v", model.picker)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "1", Code: '1', BaseCode: '1'})
	if fake.logoutProvider != "" || !model.picker.active() {
		t.Fatalf("logout accepted a numeric shortcut: provider=%q picker=%#v", fake.logoutProvider, model.picker)
	}
	model, command = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if command == nil {
		t.Fatal("logout did not schedule credential removal")
	}
	model, _ = model.update(command())
	if fake.logoutProvider != "deepseek" {
		t.Fatalf("logout provider = %q", fake.logoutProvider)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEsc, BaseCode: tea.KeyEsc})
	if turnCtx.Err() == nil {
		t.Fatal("logout lost the active turn's cancellation")
	}
}

func TestLoginPickerSeparatesModelProvidersFromToolServices(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/model",
		providers: []ProviderStatus{
			{Name: "tavily", Source: "none", Description: "web search", ToolService: true},
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/login")
	model, _ = model.submitInput()

	if len(model.picker.items) != 2 || model.picker.items[0].value != "deepseek" ||
		model.picker.items[1].value != "tavily" || !model.picker.items[1].dividerBefore {
		t.Fatalf("login picker groups = %#v", model.picker.items)
	}
	rendered := model.renderPicker()
	modelLine, dividerLine, toolLine := -1, -1, -1
	for index, line := range rendered {
		switch {
		case strings.Contains(line, "deepseek"):
			modelLine = index
		case strings.Contains(line, "──"):
			dividerLine = index
		case strings.Contains(line, "tavily"):
			toolLine = index
		}
	}
	if modelLine < 0 || dividerLine <= modelLine || toolLine <= dividerLine {
		t.Fatalf("login picker lines = %#v", rendered)
	}
}

func TestStartupLoginPickerCanSwitchToConfiguredProvider(t *testing.T) {
	fake := &fakeAgent{
		model:       "deepseek/model",
		knownModels: []string{"deepseek/model", "openrouter/free", "openai/gpt-5"},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "none", Description: "model provider"},
			{Name: "openrouter", Source: "environment override", Description: "model provider"},
			{Name: "openai", Source: "none", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	if model.picker.kind != pickerLogin || !model.picker.startupLogin || len(model.picker.items) != 3 || model.picker.index != 0 {
		t.Fatalf("startup picker = %#v", model.picker)
	}
	if !strings.Contains(model.picker.items[1].description, "environment credential") || model.picker.items[1].modelURI != "openrouter/free" {
		t.Fatalf("OpenRouter item = %#v", model.picker.items[1])
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "2", Code: '2', BaseCode: '2'})
	if fake.model != "openrouter/free" || model.loginProvider != "" {
		t.Fatalf("model=%q login=%q", fake.model, model.loginProvider)
	}
}

func TestStartupLoginToAlternativeProviderFinishesModelSwitch(t *testing.T) {
	fake := &fakeAgent{
		model:       "deepseek/model",
		knownModels: []string{"deepseek/model", "openrouter/free"},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "none", Description: "model provider"},
			{Name: "openrouter", Source: "none", Description: "model provider", CredentialURL: "https://example.test/openrouter"},
		},
	}
	model := testScreenModel(t, fake)
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyDown, BaseCode: tea.KeyDown})
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if model.loginProvider != "openrouter" || model.loginSelection.uri != "openrouter/free" || model.secret.EchoMode != textinput.EchoPassword {
		t.Fatalf("pending login: provider=%q model=%q", model.loginProvider, model.loginSelection.uri)
	}
	model.secret.SetValue("openrouter-secret")
	model, command := model.submitInput()
	if command == nil {
		t.Fatal("login did not schedule credential storage")
	}
	model, _ = model.update(command())
	if fake.loginProvider != "openrouter" || fake.loginToken != "openrouter-secret" || fake.model != "openrouter/free" {
		t.Fatalf("login/switch: provider=%q token=%q model=%q", fake.loginProvider, fake.loginToken, fake.model)
	}
	if fake.model != "openrouter/free" || model.loginProvider != "" || model.loginSelection.uri != "" {
		t.Fatalf("screen state: model=%q login=%q pending=%q", fake.model, model.loginProvider, model.loginSelection.uri)
	}
}

func TestModelPickerShowsCredentialStateAndDefersMissingLogin(t *testing.T) {
	fake := &fakeAgent{
		model:       "deepseek/model",
		knownModels: []string{"deepseek/model", "openrouter/free"},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
			{Name: "openrouter", Source: "none", Description: "model provider"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	if model.picker.kind != pickerModel || len(model.picker.items) != 3 || model.picker.items[0].description != "" || model.picker.items[1].description != "login required" {
		t.Fatalf("model picker = %#v", model.picker)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "openrouter", Code: 'o', BaseCode: 'o'})
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if fake.model != "deepseek/model" || model.loginProvider != "openrouter" || model.loginSelection.uri != "openrouter/free" {
		t.Fatalf("deferred selection: model=%q login=%q pending=%q", fake.model, model.loginProvider, model.loginSelection.uri)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape, BaseCode: tea.KeyEscape})
	if model.loginProvider != "" || model.picker.kind != pickerModel || model.picker.query != "openrouter" || model.picker.items[model.picker.index].value != "openrouter/free" {
		t.Fatalf("restored model picker = %#v, login=%q", model.picker, model.loginProvider)
	}
}

func TestModelPickerShowsCuratedRouteFacts(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/model",
		modelChoices: []ModelChoice{
			{URI: "deepseek/model"},
			{
				URI: "opencode-go/gpt-5.6-luna", Name: "GPT 5.6 Luna", Protocol: "responses",
				ContextWindow: 922_000,
			},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
			{Name: "opencode-go", Source: "none", Description: "OpenCode Go subscription"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	// The split matters, not the styling: what a route always says (a barrier
	// to using it) against what only the selected route says (a reminder).
	item := model.picker.items[1]
	if item.label != "opencode-go/gpt-5.6-luna" || !item.dimmed || item.description != "login required" ||
		item.activeDetail != "922K context" || strings.Contains(item.activeDetail, "~922K") ||
		strings.Contains(item.activeDetail, "responses") {
		t.Fatalf("OpenCode choice = %#v", item)
	}
}

func TestModelPickerFiltersRoutesAsTheQueryIsTyped(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/deepseek-v4-flash",
		modelChoices: []ModelChoice{
			{URI: "deepseek/deepseek-v4-flash", Name: "DeepSeek V4 Flash"},
			{URI: "opencode-go/gpt-5.6-luna", Name: "OpenCode Go · GPT 5.6 Luna"},
			{URI: "opencode-go/kimi-k3", Name: "OpenCode Go · Kimi K3"},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store"},
			{Name: "opencode-go", Source: "auth store"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	// One key at a time, the way a terminal delivers them: the query narrows on
	// every keystroke, including the digits.
	for _, r := range "opencode-go 5.6" {
		model, _ = model.handleKey(tea.KeyPressMsg{Text: string(r), Code: r, BaseCode: r})
	}
	visible := model.picker.visibleIndices()
	if model.picker.query != "opencode-go 5.6" || len(visible) != 2 || model.picker.items[visible[0]].value != "opencode-go/gpt-5.6-luna" || !model.picker.items[visible[1]].custom {
		t.Fatalf("filtered model picker = %#v, visible=%#v", model.picker, visible)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if fake.model != "opencode-go/gpt-5.6-luna" {
		t.Fatalf("selected model = %q", fake.model)
	}
}

func TestModelPickerSearchAcceptsPastedText(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/flash",
		modelChoices: []ModelChoice{
			{URI: "deepseek/flash", Name: "DeepSeek V4 Flash"},
			{URI: "opencode-go/kimi-k3", Name: "OpenCode Go · Kimi K3"},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store"},
			{Name: "opencode-go", Source: "auth store"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	updated, _ := model.Update(tea.PasteMsg{Content: "opencode-go/kimi-k3\n"})
	model = updated.(screenModel)
	visible := model.picker.visibleIndices()
	if model.picker.query != "opencode-go/kimi-k3 " || len(visible) != 2 || model.picker.items[visible[0]].value != "opencode-go/kimi-k3" {
		t.Fatalf("pasted query = %q, visible = %#v", model.picker.query, visible)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if fake.model != "opencode-go/kimi-k3" {
		t.Fatalf("selected model = %q", fake.model)
	}
}

func TestModelPickerPlacesDefaultEffortMidLadderAndClampsAtBothEnds(t *testing.T) {
	if got := orderedReasoningEfforts([]string{"", "none", "low", "medium", "high", "xhigh", "max"}); strings.Join(got, ",") != "none,low,medium,,high,xhigh,max" {
		t.Fatalf("seven step ladder = %#v", got)
	}
	// Nothing to place before the default when there is a single explicit step.
	if got := orderedReasoningEfforts([]string{"", "high"}); strings.Join(got, ",") != ",high" {
		t.Fatalf("two step ladder = %#v", got)
	}
	if got := orderedReasoningEfforts(nil); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty ladder = %#v", got)
	}
	fake := &fakeAgent{
		model: "opencode-go/deepseek-v4-flash",
		modelChoices: []ModelChoice{
			{
				URI: "opencode-go/deepseek-v4-flash", Name: "OpenCode Go · DeepSeek V4 Flash",
				ContextWindow: 1_000_000, ReasoningEfforts: []string{"", "low", "high", "max"},
			},
			{
				URI: "opencode-go/gpt-5.6-luna", Name: "OpenCode Go · GPT 5.6 Luna",
				ContextWindow: 922_000, ReasoningEfforts: []string{"", "none", "low", "medium", "high", "xhigh", "max"},
			},
		},
		providers: []ProviderStatus{{Name: "opencode-go", Source: "auth store"}},
	}
	model := testScreenModel(t, fake)
	model.resize(80, 24)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	if got := model.picker.items[0].efforts; strings.Join(got, ",") != "low,,high,max" {
		t.Fatalf("effort ladder = %#v", got)
	}
	// A model without a saved choice starts at the provider default.
	if got := selectedModelEffort(model.picker.items[1]); got != "" {
		t.Fatalf("effort of an unselected route = %q", got)
	}
	// Width, not wording: the hint used to be truncated away entirely on an
	// 80 column terminal, which is where most of these rows are read.
	if rendered := strings.Join(model.renderPicker(), "\n"); !strings.Contains(rendered, "effort") {
		t.Fatalf("effort hint at 80 columns = %q", rendered)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyRight, BaseCode: tea.KeyRight})
	if got := selectedModelEffort(model.picker.items[0]); got != "high" {
		t.Fatalf("right from the default effort = %q", got)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyLeft, BaseCode: tea.KeyLeft})
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyLeft, BaseCode: tea.KeyLeft})
	if got := selectedModelEffort(model.picker.items[0]); got != "low" {
		t.Fatalf("left from the default effort = %q", got)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyLeft, BaseCode: tea.KeyLeft})
	if got := selectedModelEffort(model.picker.items[0]); got != "low" {
		t.Fatalf("effort before the first step = %q", got)
	}
	for range 5 {
		model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyRight, BaseCode: tea.KeyRight})
	}
	if got := selectedModelEffort(model.picker.items[0]); got != "max" {
		t.Fatalf("effort past the last step = %q", got)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if fake.reasoningEffort != "max" {
		t.Fatalf("selected effort = %q", fake.reasoningEffort)
	}
}

func TestModelPickerPreservesLiveEffortAndRestoresAvailableChoices(t *testing.T) {
	fake := &fakeAgent{
		model: "openai/future-model", reasoningEffort: "provider-level",
		modelChoices: []ModelChoice{
			{URI: "openai/future-model", ReasoningEfforts: []string{"", "high"}},
			{URI: "openai/other-model", ReasoningEfforts: []string{"", "low", "high"}, SavedEffort: "max"},
			{URI: "openai/previous-model", ReasoningEfforts: []string{"", "low", "high"}, SavedEffort: "high"},
		},
		providers: []ProviderStatus{{Name: "openai", Source: "auth store"}},
	}
	model := testScreenModel(t, fake)
	model.resize(120, 24)
	model.openModelPicker()
	if selectedModelEffort(model.picker.items[0]) != "provider-level" {
		t.Fatal("opening picker lost the current effort")
	}
	if selectedModelEffort(model.picker.items[1]) != "" {
		t.Fatal("a discontinued effort should fall back to the provider default")
	}
	if selectedModelEffort(model.picker.items[2]) != "high" {
		t.Fatal("opening picker lost the previous model's effort")
	}
	if rendered := strings.Join(model.renderPicker(), "\n"); !strings.Contains(rendered, "provider-level") {
		t.Fatalf("current effort is not visible: %s", rendered)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if fake.reasoningEffort != "provider-level" || model.picker.kind != pickerNone {
		t.Fatalf("selecting current model changed effort or kept picker open: effort=%q picker=%d", fake.reasoningEffort, model.picker.kind)
	}
}

func TestModelPickerKeepsSearchForCustomModelEntry(t *testing.T) {
	fake := &fakeAgent{
		model:       "deepseek/model",
		knownModels: []string{"deepseek/model"},
		providers:   []ProviderStatus{{Name: "deepseek", Source: "auth store"}},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "other/custom", Code: 'o', BaseCode: 'o'})
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	if model.picker.active() || model.composer.value() != "/model other/custom" {
		t.Fatalf("custom model input = %q, picker=%#v", model.composer.value(), model.picker)
	}
}

func TestModelPickerKeepsCurrentFirstAndMovesLoginRequiredRoutesAfterAvailable(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/current",
		modelChoices: []ModelChoice{
			{URI: "deepseek/current"},
			{URI: "openrouter/login-required"},
			{URI: "openai/available"},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store"},
			{Name: "openrouter", Source: "none"},
			{Name: "openai", Source: "environment override"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	got := []string{model.picker.items[0].value, model.picker.items[1].value, model.picker.items[2].value}
	if strings.Join(got, ",") != "deepseek/current,openai/available,openrouter/login-required" || !model.picker.items[2].dimmed {
		t.Fatalf("model order = %#v; picker=%#v", got, model.picker)
	}
}

func TestModelPickerMarksEstimatedFallbackWithoutRepeatingProtocol(t *testing.T) {
	description := modelChoiceDescription(ModelChoice{
		Protocol:      "chat_completions",
		ContextWindow: 128 * 1024, ContextWindowEstimated: true,
	})
	if description != "~131K context" || strings.Contains(description, "Chat Completions") {
		t.Fatalf("estimated description = %q", description)
	}
}

func TestModelPickerKeepsUnavailableRoutesInDetails(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/model",
		modelChoices: []ModelChoice{
			{URI: "deepseek/model"},
			{
				URI: "opencode-go/minimax-m3", Name: "MiniMax M3", Protocol: "anthropic_messages",
				Unavailable: true,
			},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store", Description: "model provider"},
			{Name: "opencode-go", Source: "auth store", Description: "OpenCode Go subscription"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model")
	model, _ = model.submitInput()
	if len(model.picker.items) != 3 || model.picker.items[1].label != "Unavailable routes…" || model.picker.items[1].value != "" {
		t.Fatalf("model picker = %#v", model.picker)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "minimax", Code: 'm', BaseCode: 'm'})
	if model.picker.items[model.picker.index].label != "Unavailable routes…" {
		t.Fatalf("unavailable route search = %#v", model.picker)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter, BaseCode: tea.KeyEnter})
	details := strings.Join(model.transcript.lines, "\n")
	if !strings.Contains(details, "MiniMax M3 (opencode-go/minimax-m3)") ||
		!strings.Contains(details, "Anthropic Messages") || fake.model != "deepseek/model" {
		t.Fatalf("unavailable details = %q, model = %q", details, fake.model)
	}
}

func TestModelPickerAsksForProtocolOnlyWhenTheRouteNeedsOne(t *testing.T) {
	fake := &fakeAgent{
		model:    "deepseek/model",
		modelErr: &modelapi.APIRequiredError{URI: "opencode-go/ox-alpha-free"},
		modelChoices: []ModelChoice{
			{URI: "deepseek/model"},
			{URI: "opencode-go/minimax-m3", Protocol: "anthropic_messages"},
			{URI: "opencode-go/glm-5.3", Protocol: "chat_completions"},
		},
		providers: []ProviderStatus{
			{Name: "deepseek", Source: "auth store"},
			{Name: "opencode-go", Source: "auth store"},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model opencode-go/ox-alpha-free")
	model, _ = model.submitInput()
	if model.picker.kind != pickerModelAPI || len(model.picker.items) != 4 || model.picker.pendingModel.uri != "opencode-go/ox-alpha-free" {
		t.Fatalf("protocol picker = %#v", model.picker)
	}
	if model.picker.items[2].value != "anthropic_messages" || model.picker.items[2].description != "like minimax-m3" {
		t.Fatalf("protocol rows = %#v", model.picker.items)
	}
	if model.picker.items[0].label != "OpenAI Chat Completions" || model.picker.items[1].label != "Open Responses" ||
		model.picker.items[2].label != "Anthropic Messages" || model.picker.items[3].label != "Gemini" {
		t.Fatalf("protocol labels = %#v", model.picker.items)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Text: "3", Code: '3', BaseCode: '3'})
	if model.modelContextSelection.uri == "" || model.modelContextSelection.api != "anthropic_messages" ||
		fake.model != "deepseek/model" || model.picker.active() {
		t.Fatalf("context step = %#v, model = %q, picker = %#v", model.modelContextSelection, fake.model, model.picker)
	}
	model.composer.setValue("1M")
	model, _ = model.submitInput()
	if fake.model != "opencode-go/ox-alpha-free" || fake.modelAPI != "anthropic_messages" ||
		fake.modelContext != 1_000_000 || model.modelContextSelection.uri != "" {
		t.Fatalf("selected route = %q protocol %q context %d", fake.model, fake.modelAPI, fake.modelContext)
	}
}

func TestModelProtocolChoiceCancelsIntoTheTypedForm(t *testing.T) {
	fake := &fakeAgent{
		model:     "deepseek/model",
		modelErr:  &modelapi.APIRequiredError{URI: "opencode-go/ox-alpha-free"},
		providers: []ProviderStatus{{Name: "opencode-go", Source: "auth store"}},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model opencode-go/ox-alpha-free")
	model, _ = model.submitInput()
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape, BaseCode: tea.KeyEscape})
	transcript := strings.Join(model.transcript.lines, "\n")
	if model.picker.active() || fake.model != "deepseek/model" {
		t.Fatalf("cancelled protocol choice: model=%q picker=%#v", fake.model, model.picker)
	}
	// The transcript wraps, so the retry line is checked by its parts.
	if !strings.Contains(transcript, "retry with /model") || !strings.Contains(transcript, "chat_completions") {
		t.Fatalf("cancel notice = %q", transcript)
	}
}

func TestModelContextChoiceValidatesAndCancelsIntoTheTypedForm(t *testing.T) {
	fake := &fakeAgent{model: "deepseek/model"}
	model := testScreenModel(t, fake)
	model.askModelContextWindow(modelSelection{uri: "opencode-go/ox-alpha-free", api: "responses"})
	model.composer.setValue("plenty")
	model, _ = model.submitInput()
	if model.modelContextSelection.uri == "" || fake.model != "deepseek/model" ||
		!strings.Contains(strings.Join(model.transcript.lines, "\n"), "128K or 1M") {
		t.Fatalf("invalid context input = pending %#v, model %q", model.modelContextSelection, fake.model)
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape, BaseCode: tea.KeyEscape})
	transcript := strings.Join(model.transcript.lines, "\n")
	if model.modelContextSelection.uri != "" || !strings.Contains(transcript, "/model") {
		t.Fatalf("cancelled context choice: pending %#v, transcript %q", model.modelContextSelection, transcript)
	}
}

func TestParseModelTokenCount(t *testing.T) {
	for input, want := range map[string]int{
		"128K": 128_000, "1M": 1_000_000, "1_048_576": 1_048_576,
	} {
		got, err := parseModelTokenCount(input)
		if err != nil || got != want {
			t.Errorf("parseModelTokenCount(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0", "-1M", "1.5M", "many"} {
		if got, err := parseModelTokenCount(input); err == nil {
			t.Errorf("parseModelTokenCount(%q) = %d, want error", input, got)
		}
	}
}

func TestModelPickerNamesProtocolOnlyForRoutesTheUserChoseItFor(t *testing.T) {
	chosen := modelChoiceActiveDetail(ModelChoice{
		Protocol: "chat_completions", ProtocolExplicit: true,
		ContextWindow: 128 * 1024, ContextWindowEstimated: true,
	})
	reviewed := modelChoiceActiveDetail(ModelChoice{
		Protocol: "chat_completions", ContextWindow: 1_000_000,
	})
	if chosen != "~131K context · OpenAI Chat Completions" || reviewed != "1M context" {
		t.Fatalf("active details = %q / %q", chosen, reviewed)
	}
}

func TestModelCommandKeepsRememberedContextForSingleAPIModel(t *testing.T) {
	fake := &fakeAgent{
		model: "deepseek/current",
		modelChoices: []ModelChoice{
			{URI: "deepseek/current"},
			{URI: "deepseek/future", ContextWindow: 1_000_000},
		},
		providers: []ProviderStatus{{Name: "deepseek", Source: "auth store"}},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/model deepseek/future")
	model, _ = model.submitInput()
	if fake.model != "deepseek/future" || fake.modelContext != 1_000_000 {
		t.Fatalf("selected model = %q, context = %d", fake.model, fake.modelContext)
	}
}

func TestExternallyManagedAccessNeverPromptsForLogin(t *testing.T) {
	fake := &fakeAgent{
		model:     "deepseek/model",
		providers: []ProviderStatus{{Name: "deepseek", Source: "external"}, {Name: "openai-codex", Source: "external"}},
	}
	screen := testScreenModel(t, fake)
	if screen.picker.active() || screen.loginProvider != "" {
		t.Fatal("startup prompted for credentials")
	}
	// A restored model can be unavailable before the first credential command.
	fake.modelChoices = []ModelChoice{{URI: fake.model, Unavailable: true}}
	screen = testScreenModel(t, fake)
	for _, command := range []string{"/logout deepseek", "/login", "/logout", "/login openai-codex"} {
		screen.composer.setValue(command)
		before := len(screen.transcript.blocks)
		screen, _ = screen.submitInput()
		if screen.picker.active() || screen.loginProvider != "" || len(screen.transcript.blocks) == before ||
			screen.transcript.blocks[before].kind != screenBlockSystem || !strings.Contains(screen.transcript.blocks[before].text, "externally") {
			t.Errorf("expected external credential notice for %s", command)
		}
	}
}
