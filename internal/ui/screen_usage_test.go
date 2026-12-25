package ui

import (
	"strings"
	"testing"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/model"
)

func TestUsageReportSeparatesSessionTurnAndUpstreamCosts(t *testing.T) {
	// This turn was retried after a failed call with a final usage receipt.
	// An earlier subscription call has token counts but no price.
	attempts := []agent.ModelAttemptRecord{
		{RunID: "one", RequestID: "a", Attempt: 1, Provider: "openai-codex", Model: "gpt", Usage: model.Usage{
			Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(100), OutputTokens: new(10)},
		}},
		{RunID: "two", RequestID: "b", Attempt: 1, Provider: "openrouter", Model: "vendor/m", Outcome: agent.ModelAttemptFailed, Usage: model.Usage{
			Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(300), OutputTokens: new(20), CachedInputTokens: new(50)},
			Costs: []model.ReportedCost{{Kind: "account_charge", Amount: "0.10", Currency: "USD"}},
		}},
		{RunID: "two", RequestID: "b", Attempt: 2, Provider: "openrouter", Model: "vendor/m", Usage: model.Usage{
			Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(300), OutputTokens: new(80), CachedInputTokens: new(250)},
			Costs: []model.ReportedCost{
				{Kind: "account_charge", Amount: "2e-1", Currency: "USD"},
				{Kind: "upstream_inference", Amount: "0.75", Currency: "USD"},
			},
		}},
		{Purpose: agent.ModelRequestCompaction, RequestID: "c", Attempt: 1, Provider: "openrouter", Model: "vendor/m", Usage: model.Usage{
			Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(100), OutputTokens: new(10)},
			Costs: []model.ReportedCost{{Kind: "account_charge", Amount: "0.04", Currency: "USD"}},
		}},
	}
	report := agent.UsageReport{Complete: true}
	for _, attempt := range attempts {
		report.Attempts = append(report.Attempts, agent.ModelAttempt{ModelAttemptRecord: attempt})
		report.Usage = report.Usage.Add(attempt.Usage.Tokens.Known())
	}
	text := formatUsageReport(report)
	got := strings.Join(strings.Fields(text), " ")
	for _, want := range []string{
		"Input 800 · 300 cached (partial)", "Output 120", "Requests 3 · 1 retry",
		"openai-codex/gpt · 100 in · 10 out", "openrouter/vendor/m · 700 in · 110 out · $0.34",
		"Session $0.34 (partial) · BYOK upstream $0.75 (partial)", "Last turn $0.30 · BYOK upstream $0.75 (partial)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

func TestUsageReportDistinguishesZeroChargeFromMissingUsage(t *testing.T) {
	report := agent.UsageReport{Attempts: []agent.ModelAttempt{{ModelAttemptRecord: agent.ModelAttemptRecord{
		RunID: "run", Attempt: 1, Outcome: agent.ModelAttemptStarted, Usage: model.Usage{Status: model.UsageUnavailable},
	}}}}
	got := formatUsageReport(report)
	if !strings.Contains(got, "Usage · partial") || !strings.Contains(got, "unknown") || strings.Contains(got, "Cost") {
		t.Fatalf("in-flight request = %q", got)
	}
	first := &report.Attempts[0]
	first.Outcome = agent.ModelAttemptCompleted
	first.Usage = model.Usage{
		Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(25), OutputTokens: new(5)},
		Costs: []model.ReportedCost{{Kind: "account_charge", Amount: "0", Currency: "USD"}},
	}
	report.Complete, report.Usage = true, first.Usage.Tokens.Known()
	if got := formatUsageReport(report); !strings.Contains(got, "$0") || strings.Contains(got, "partial") {
		t.Fatalf("free call = %q", got)
	}

	first.Usage = model.Usage{
		Status: model.UsageFinal, Tokens: model.ReportedTokens{InputTokens: new(1000), CachedInputTokens: new(3), OutputTokens: new(5)},
		Costs: []model.ReportedCost{{Kind: "account_charge", Amount: "-0.05", Currency: "USD"}},
	}
	report.Usage = first.Usage.Tokens.Known()
	if got := formatUsageReport(report); !strings.Contains(got, "3 cached (<1%)") || !strings.Contains(got, "-$0.05") {
		t.Fatalf("small cache and negative cost = %q", got)
	}
}
