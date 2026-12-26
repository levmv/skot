package ui

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/app"
	"github.com/levmv/skot/internal/toolpolicy"
	modelapi "github.com/levmv/skot/model"
)

func TestStatusCommandAndHiddenContextAlias(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("SK_COLOR", "always")
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		tokens := modelapi.ReportedTokens{InputTokens: new(500), CachedInputTokens: new(400), OutputTokens: new(20), ReasoningTokens: new(0)}
		fake := &fakeAgent{
			sessionID: "session_0f3a824b1c92abcd", model: "openai-codex/gpt-6-astra", reasoningEffort: "high",
			toolSet: "default", scope: "workspace", theme: ThemeDark,
			contextReport: agent.ContextReport{
				Window: 100_000, InputLimit: 80_000, CompactionThreshold: 50_000, TotalInputTokens: 12_500, AvailableInputTokens: 67_500,
				InstructionTokens: 100, ToolTokens: 400, HistoryTokens: 12_000,
			},
			usage: agent.UsageReport{Complete: true, Usage: tokens.Known(), Attempts: []agent.ModelAttempt{{
				ModelAttemptRecord: agent.ModelAttemptRecord{
					Provider: "openai-codex", Model: "gpt-6-astra", Usage: modelapi.Usage{Status: modelapi.UsageFinal, Tokens: tokens},
				},
			}}},
			accountQuotas: app.AccountQuotas{
				FiveHour: app.AccountQuota{Window: 5 * time.Hour, RemainingPercent: 73, ResetsAt: now.Add(134 * time.Minute)},
				Weekly:   app.AccountQuota{Window: 7 * 24 * time.Hour, RemainingPercent: 41, ResetsAt: now.Add(78 * time.Hour)},
			},
		}
		screen := testScreenModel(t, fake)
		screen.config.Root = "/work"
		screen.composer.setValue("/")
		screen.syncCommandSuggestions()
		if got := screen.composer.suggestions; !slices.Contains(got, "/status") || slices.Contains(got, "/context") {
			t.Fatalf("suggestions = %q", got)
		}
		for _, command := range []string{"/status", "/context"} {
			screen.composer.setValue(command)
			screen.syncCommandSuggestions()
			submitted, cmd := screen.submitInput()
			if cmd == nil {
				t.Fatalf("%s did not collect usage", command)
			}
			screen, _ = submitted.update(cmd())
			block := screen.transcript.blocks[len(screen.transcript.blocks)-1]
			text := block.text
			got := strings.Join(strings.Fields(text), " ")
			for _, want := range []string{
				"Session 0f3a824b1c92", "openai-codex/gpt-6-astra · high", "Workspace /work", "default · workspace",
				"~25% of 50k auto-compaction threshold", "12.5k / 80k", "history 12k", "Input 500 · 400 cached (80%)", "Output 20 · 0 reasoning",
				"5 hours 73% left · resets in 2h 14m", "Weekly 41% left · resets in 3d 6h",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("%s missing %q in\n%s", command, want, text)
				}
			}
			if strings.Contains(got, "Cost") || strings.Contains(got, "By model") || strings.Contains(got, "cache writes") {
				t.Fatalf("unexpected details in\n%s", text)
			}

			// Ignore column padding when checking where the muted label ends.
			rendered := strings.Join(screen.renderBlockLines(block), "\n")
			compact := strings.ReplaceAll(rendered, " ", "")
			value := fake.model + "·" + fake.reasoningEffort
			if !strings.Contains(rendered, screen.summaryStyle.Render("Session")) ||
				!strings.Contains(compact, screen.mutedStyle.Render("Model")+value) ||
				strings.Contains(compact, screen.mutedStyle.Render(value)) {
				t.Fatalf("%s styled report = %q", command, rendered)
			}
		}
	})
}

func TestFooterShowsOptionalWeeklyQuota(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	for _, test := range []struct {
		name   string
		quotas app.AccountQuotas
		want   string
	}{
		{"remaining", app.AccountQuotas{Weekly: app.AccountQuota{Window: 7 * 24 * time.Hour, RemainingPercent: 73}}, " · week 73% left"},
		{"exhausted", app.AccountQuotas{Weekly: app.AccountQuota{Window: 7 * 24 * time.Hour, RemainingPercent: 0}}, " · week 0% left"},
		{"nearly exhausted", app.AccountQuotas{Weekly: app.AccountQuota{Window: 7 * 24 * time.Hour, RemainingPercent: 0.1}}, " · week <1% left"},
		{"unavailable", app.AccountQuotas{}, ""},
		{"another period", app.AccountQuotas{FiveHour: app.AccountQuota{Window: 5 * time.Hour, RemainingPercent: 73}}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeAgent{model: "openai-codex/gpt-6-astra", theme: ThemeLight, accountQuotas: test.quotas}
			model, err := newScreenModel(t.Context(), fake, Config{Root: "/work"}, &bytes.Buffer{})
			if err != nil {
				t.Fatal(err)
			}
			model.resize(120, 24)
			if got, want := model.footerLine(), fake.model+test.want+" · /work"; got != want {
				t.Fatalf("footer = %q, want %q", got, want)
			}
		})
	}
}

func TestFooterOmitsQuotaWhenItWouldCrowdTheModelAndContext(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{
		model: "openai-codex/gpt-6-astra", theme: ThemeLight,
		accountQuotas: app.AccountQuotas{Weekly: app.AccountQuota{Window: 7 * 24 * time.Hour, RemainingPercent: 73}},
		contextReport: agent.ContextReport{Window: 100_000, TotalInputTokens: 12_000},
	}
	model, err := newScreenModel(t.Context(), fake, Config{Root: "/work"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	model.resize(50, 24)
	got := model.footerLine()
	if strings.Contains(got, "week") || !strings.Contains(got, fake.model) || !strings.Contains(got, "ctx ~12%") || visibleLen(got) > model.contentWidth() {
		t.Fatalf("narrow footer = %q", got)
	}
}

func TestFooterShowsModelToolsRootAndContext(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{
		model:   "deepseek/deepseek-v4-flash",
		toolSet: "edit",
		theme:   ThemeLight,
		contextReport: agent.ContextReport{
			Window: 100_000, InputLimit: 80_000, TotalInputTokens: 68_000,
		},
	}
	model, err := newScreenModel(context.Background(), fake, Config{Root: "/home/me/work"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	model.resize(160, 24)

	want := "deepseek/deepseek-v4-flash · ctx ~85% · edit · /home/me/work"
	if got := model.footerLine(); got != want {
		t.Fatalf("footer = %q, want %q", got, want)
	}
	frame := model.inlineFrame()
	if len(frame.dynamic) < 2 || frame.dynamic[len(frame.dynamic)-2] != "" || frame.dynamic[len(frame.dynamic)-1] != "  "+want {
		t.Fatalf("footer frame tail = %#v", frame.dynamic)
	}
}

func TestFooterHighlightsContextAtDisplayed75Percent(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("SK_COLOR", "always")
	footer := func(t *testing.T, total int) (string, screenModel) {
		t.Helper()
		fake := &fakeAgent{
			model: "openai/gpt", theme: ThemeDark,
			contextReport: agent.ContextReport{
				Window: 1_000_000, InputLimit: 967_232, CompactionThreshold: 100_000, TotalInputTokens: total,
			},
		}
		model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		model.resize(80, 24)
		return model.footerLine(), model
	}

	below, belowModel := footer(t, 74_499)
	if !strings.Contains(below, belowModel.mutedStyle.Render("ctx ~74%")) || strings.Contains(below, belowModel.warningStyle.Render("ctx ~74%")) {
		t.Fatalf("context below threshold = %q", below)
	}
	atThreshold, thresholdModel := footer(t, 74_500)
	if !strings.Contains(atThreshold, thresholdModel.warningStyle.Render("ctx ~75%")) ||
		!strings.Contains(atThreshold, thresholdModel.mutedStyle.Render("openai/gpt")) {
		t.Fatalf("context at threshold = %q", atThreshold)
	}
}

func TestFooterShowsReasoningEffortOnlyWhenChosen(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	newFooter := func(t *testing.T, effort string) string {
		t.Helper()
		fake := &fakeAgent{model: "openai/gpt-5.2", toolSet: toolpolicy.ToolSetDefault, theme: ThemeLight, reasoningEffort: effort}
		model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		model.resize(160, 24)
		return model.footerLine()
	}
	if got := newFooter(t, "high"); got != "openai/gpt-5.2 high" {
		t.Fatalf("chosen effort footer = %q", got)
	}
	// The default effort is the empty string; naming it would assert a choice
	// the user never made.
	if got := newFooter(t, ""); got != "openai/gpt-5.2" {
		t.Fatalf("default effort footer = %q", got)
	}
}

func TestFooterNamesTheToolSetOnlyWhenItIsNotTheDefault(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	newFooter := func(t *testing.T, toolSet string) string {
		t.Helper()
		fake := &fakeAgent{model: "openai/gpt-5.2", toolSet: toolSet, theme: ThemeLight}
		model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		model.resize(160, 24)
		return model.footerLine()
	}
	if got := newFooter(t, toolpolicy.ToolSetReadOnly); got != "openai/gpt-5.2 · read-only" {
		t.Fatalf("restricted tool set footer = %q", got)
	}
	if got := newFooter(t, toolpolicy.ToolSetDefault); got != "openai/gpt-5.2" {
		t.Fatalf("default tool set footer = %q", got)
	}
}

func TestFooterShowsLiveMachineScopeBeforeRoot(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{
		model: "openai/gpt-5.2", toolSet: toolpolicy.ToolSetDefault, theme: ThemeLight,
		scope: "machine",
	}
	model, err := newScreenModel(context.Background(), fake, Config{Root: "/work"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	model.resize(160, 24)
	if got := model.footerLine(); got != "openai/gpt-5.2 · scope: machine · /work" {
		t.Fatalf("machine footer = %q", got)
	}
	fake.scope = "workspace"
	if got := model.footerLine(); got != "openai/gpt-5.2 · /work" {
		t.Fatalf("updated workspace footer = %q", got)
	}
}

func TestFooterShowsCurrentImageOmissionStatus(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{model: "openai/gpt", theme: ThemeLight}
	fake.state.ImageDelivery = agent.ImageDeliveryObservedRecord{Status: agent.ImageDeliveryRejected}
	model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if got := model.footerLine(); got != "openai/gpt · images omitted" {
		t.Fatalf("rejected image footer = %q", got)
	}
	fake.state.ImageDelivery = agent.ImageDeliveryObservedRecord{}
	model.refreshSessionStatus()
	if got := model.footerLine(); got != "openai/gpt" {
		t.Fatalf("unknown image footer = %q", got)
	}
}

func TestFooterHighlightsMachineScope(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("SK_COLOR", "always")
	fake := &fakeAgent{model: "openai/gpt-5.2", scope: "machine", theme: ThemeDark}
	model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	got := model.footerLine()
	if !strings.Contains(got, model.warningStyle.Render("scope: machine")) ||
		strings.Contains(got, model.mutedStyle.Render("scope: machine")) {
		t.Fatalf("machine footer = %q", got)
	}
}

func TestFooterOmitsUnavailableContextAndUsage(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{model: "openai/gpt", toolSet: toolpolicy.ToolSetReadOnly, theme: ThemeLight}
	model, err := newScreenModel(context.Background(), fake, Config{Root: "/work"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	model.resize(80, 24)
	if got := model.footerLine(); got != "openai/gpt · read-only · /work" {
		t.Fatalf("footer = %q", got)
	}
}

func TestFooterTruncatesRootInTheMiddle(t *testing.T) {
	t.Setenv("SK_COLOR", "never")
	fake := &fakeAgent{model: "m", toolSet: "edit", theme: ThemeLight}
	model, err := newScreenModel(context.Background(), fake, Config{Root: "/very/long/path/to/a/workspace"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	model.resize(23, 24)
	got := model.footerLine()
	if got != "m · edit · /ver…pace" {
		t.Fatalf("footer = %q", got)
	}
	if visibleLen(got) > model.contentWidth() {
		t.Fatalf("footer width = %d, content width = %d", visibleLen(got), model.contentWidth())
	}
}

func TestTurnTickRefreshesPublishedSessionStatus(t *testing.T) {
	fake := &fakeAgent{model: "m", theme: ThemeLight}
	model, err := newScreenModel(context.Background(), fake, Config{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	fake.contextReport = agent.ContextReport{Window: 100_000, InputLimit: 80_000, TotalInputTokens: 40_000}
	fake.state.Usage = modelapi.TokenCounts{InputTokens: 1_200, OutputTokens: 40, TotalTokens: 1_240}
	model.operation.kind = operationTurn
	model, cmd := model.update(turnTickMsg{})
	if cmd == nil {
		t.Fatal("active turn did not schedule the next tick")
	}
	if model.sessionStatus != fake.SessionStatus() {
		t.Fatalf("status after tick = %#v", model.sessionStatus)
	}
}

func TestFormatTokenCountPromotesRoundedValue(t *testing.T) {
	if got := formatTokenCount(999_999); got != "1m" {
		t.Fatalf("promoted token count = %q", got)
	}
}
