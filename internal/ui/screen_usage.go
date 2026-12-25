package ui

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/model"
)

func formatUsageReport(report agent.UsageReport) string {
	legacy := report.LegacyResponses + report.UntrackedAttempts
	if len(report.Attempts) == 0 && legacy == 0 {
		return "Usage\n  No model requests yet"
	}

	var session, lastTurn usageCosts
	session.calls = legacy
	var lastRunID string
	var coverage tokenCoverage
	var retries int
	byModel := make(map[string]*modelUsage)
	var models []string
	for _, attempt := range report.Attempts {
		name := attempt.Model
		if attempt.Provider != "" {
			name = attempt.Provider + "/" + name
		}
		if byModel[name] == nil {
			byModel[name] = &modelUsage{}
			models = append(models, name)
		}
		if attempt.Attempt > 1 {
			retries++
		}
		coverage.observe(attempt.Usage.Tokens)
		prices := reportedPrices(attempt.Usage)
		byModel[name].add(attempt.Usage, prices)
		session.add(prices)
		// Compactions have no RunID. They count towards the session without
		// being attributed to an adjacent user turn.
		if attempt.RunID != "" {
			if attempt.RunID != lastRunID {
				lastRunID, lastTurn = attempt.RunID, usageCosts{}
			}
			lastTurn.add(prices)
		}
	}

	var out strings.Builder
	out.WriteString("Usage")
	if !report.Complete {
		out.WriteString(" · partial")
	}
	out.WriteString(coverage.details(report.Usage, session.calls, report.Complete))
	if len(report.Attempts) > 0 {
		requests := strconv.Itoa(len(report.Attempts) - retries)
		if retries > 0 {
			requests += fmt.Sprintf(" · %d %s", retries, plural(retries, "retry", "retries"))
		}
		if legacy > 0 {
			requests += " (partial)"
		}
		out.WriteString(statusRow("Requests", requests))
	}
	if len(models) > 1 {
		out.WriteString("\n\nBy model")
		for _, name := range models {
			out.WriteString("\n  " + name + " · " + byModel[name].summary())
		}
	}
	if cost := session.summary(); cost != "" {
		out.WriteString("\n\nCost")
		out.WriteString(statusRow("Session", cost))
		out.WriteString(statusRow("Last turn", lastTurn.summary()))
	}
	return out.String()
}

// Even a complete usage report may lack optional counters. Track presence
// separately so a missing counter never becomes a reported zero.
type tokenCoverage struct {
	input, output, cached, writes, reasoning int
}

func (coverage *tokenCoverage) observe(tokens model.ReportedTokens) {
	if tokens.InputTokens != nil {
		coverage.input++
	}
	if tokens.OutputTokens != nil {
		coverage.output++
	}
	if tokens.CachedInputTokens != nil {
		coverage.cached++
	}
	if tokens.CacheWriteInputTokens != nil {
		coverage.writes++
	}
	if tokens.ReasoningTokens != nil {
		coverage.reasoning++
	}
}

func reportedCount(count, observations int) string {
	if count == 0 && observations == 0 {
		return "unknown"
	}
	return formatTokenCount(count)
}

func (coverage tokenCoverage) details(tokens model.TokenCounts, calls int, complete bool) string {
	subset := func(count, observations int, label string) string {
		if count == 0 && observations == 0 {
			return ""
		}
		text := " · " + formatTokenCount(count) + " " + label
		if observations < calls {
			text += " (partial)"
		}
		return text
	}
	input := reportedCount(tokens.InputTokens, coverage.input)
	input += subset(tokens.CachedInputTokens, coverage.cached, "cached")
	if complete && coverage.cached == calls && tokens.InputTokens > 0 {
		percent := int(100*float64(tokens.CachedInputTokens)/float64(tokens.InputTokens) + 0.5)
		if percent == 0 && tokens.CachedInputTokens > 0 {
			input += " (<1%)"
		} else {
			input += fmt.Sprintf(" (%d%%)", percent)
		}
	}
	input += subset(tokens.CacheWriteInputTokens, coverage.writes, "cache writes")
	output := reportedCount(tokens.OutputTokens, coverage.output)
	output += subset(tokens.ReasoningTokens, coverage.reasoning, "reasoning")
	return statusRow("Input", input) + statusRow("Output", output)
}

type modelUsage struct {
	tokens   model.TokenCounts
	coverage tokenCoverage
	partial  bool
	costs    usageCosts
}

func (group *modelUsage) add(usage model.Usage, prices callPrices) {
	group.tokens = group.tokens.Add(usage.Tokens.Known())
	group.coverage.observe(usage.Tokens)
	if usage.Status != model.UsageFinal || usage.Tokens.InputTokens == nil || usage.Tokens.OutputTokens == nil {
		group.partial = true
	}
	group.costs.add(prices)
}

func (group *modelUsage) summary() string {
	input := reportedCount(group.tokens.InputTokens, group.coverage.input)
	output := reportedCount(group.tokens.OutputTokens, group.coverage.output)
	text := input + " in · " + output + " out"
	if group.partial {
		text += " (partial)"
	}
	if cost := group.costs.summary(); cost != "" {
		text += " · " + cost
	}
	return text
}

type callPrices struct {
	account, upstream *big.Rat
	final             bool
}

// Bound the decimal and exponent before asking math/big to expand a provider
// number. Sum the original decimals before rounding anything for display.
var costDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

func reportedPrices(usage model.Usage) callPrices {
	prices := callPrices{final: usage.Status == model.UsageFinal}
	for _, cost := range usage.Costs {
		if cost.Currency != "USD" || len(cost.Amount) > 64 || !costDecimal.MatchString(cost.Amount) {
			continue
		}
		amount, ok := new(big.Rat).SetString(cost.Amount)
		if !ok {
			continue
		}
		switch cost.Kind {
		case "account_charge":
			prices.account = amount
		case "upstream_inference":
			prices.upstream = amount
		}
	}
	return prices
}

type usageCosts struct {
	calls             int
	account, upstream costTotal
}

type costTotal struct {
	amount *big.Rat
	final  int
}

func (costs *usageCosts) add(prices callPrices) {
	costs.calls++
	costs.account.add(prices.account, prices.final)
	costs.upstream.add(prices.upstream, prices.final)
}

func (total *costTotal) add(amount *big.Rat, final bool) {
	if amount == nil {
		return
	}
	if total.amount == nil {
		total.amount = new(big.Rat)
	}
	total.amount.Add(total.amount, amount)
	if final {
		total.final++
	}
}

func (costs *usageCosts) summary() string {
	var parts []string
	if costs.account.amount != nil {
		parts = append(parts, costs.account.summary(costs.calls))
	}
	if costs.upstream.amount != nil {
		parts = append(parts, "BYOK upstream "+costs.upstream.summary(costs.calls))
	}
	return strings.Join(parts, " · ")
}

func (total *costTotal) summary(calls int) string {
	amount := total.amount
	prefix := "$"
	if amount.Sign() < 0 {
		prefix = "-$"
		amount = new(big.Rat).Abs(amount)
	}
	places, _ := amount.FloatPrec()
	if places == 1 {
		places = 2
	}
	var text string
	if places <= 8 && amount.Num().BitLen() <= 64 {
		text = prefix + amount.FloatString(places)
	} else {
		text = prefix + new(big.Float).SetRat(amount).Text('g', 8)
	}
	if total.final < calls {
		text += " (partial)"
	}
	return text
}
