package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/app"
)

const (
	footerSeparator             = " · "
	footerContextWarningPercent = 75
)

func (m *screenModel) refreshSessionStatus() {
	m.sessionStatus = m.agent.SessionStatus()
}

func (m screenModel) statusSelection() (model, effort, toolSet string) {
	model = strings.TrimSpace(m.agent.CurrentModel())
	effort = strings.TrimSpace(m.agent.CurrentReasoningEffort())
	if model == "" {
		// Config only applies before the agent publishes its own selection, and
		// it covers both fields: an empty effort is a valid choice (the default),
		// so it cannot decide the fallback on its own.
		model = strings.TrimSpace(m.config.ModelURI)
		effort = strings.TrimSpace(m.config.ReasoningEffort)
	}
	toolSet = strings.TrimSpace(m.agent.CurrentToolSet())
	if toolSet == "" {
		toolSet = strings.TrimSpace(m.config.ToolSet)
	}
	return model, effort, toolSet
}

type statusReportMsg struct {
	sessionID string
	usage     string
}

func (m screenModel) statusReport(msg statusReportMsg, now time.Time) string {
	var out strings.Builder
	model, effort, toolSet := m.statusSelection()
	out.WriteString("Session")
	if id := app.ShortSessionID(msg.sessionID); id != "" {
		out.WriteString(" " + id)
	}
	out.WriteString(statusRow("Model", compactFooterParts(model, effort)))
	out.WriteString(statusRow("Workspace", m.config.Root))
	out.WriteString(statusRow("Tools", compactFooterParts(toolSet, m.agent.CurrentScope())))
	if m.sessionStatus.ImageDelivery == agent.ImageDeliveryRejected {
		out.WriteString(statusRow("Images", "omitted"))
	}

	report := m.sessionStatus.ContextReport
	out.WriteString("\n\nContext")
	if report.Window > 0 {
		out.WriteString(" · " + contextPercentLabel(report))
		if report.CompactionThreshold > 0 && report.CompactionThreshold < report.InputLimit {
			out.WriteString(" of " + formatTokenCount(report.CompactionThreshold) + " auto-compaction threshold")
		} else {
			out.WriteString(" used")
		}
	}
	out.WriteString("\n  " + strings.ReplaceAll(formatContextReport(report), "\n", "\n  "))
	out.WriteString("\n\n" + msg.usage)
	if limits := formatAccountQuotas(m.agent.AccountQuotas(), now); limits != "" {
		out.WriteString("\n\nSubscription" + limits)
	}
	return out.String()
}

const statusLabelWidth = 12

func statusRow(label, value string) string {
	if value == "" {
		return ""
	}
	return fmt.Sprintf("\n  %-*s%s", statusLabelWidth, label, value)
}

func (m screenModel) footerLine() string {
	model, effort, toolSet := m.statusSelection()
	if effort != "" {
		model += " " + effort
	}
	// The footer names the tool set only when it departs from the default, the
	// same way it stays silent about a default reasoning effort. Both are there
	// to surface a deliberate choice, and the default is not one.
	if toolSet == app.ToolSetDefault {
		toolSet = ""
	}
	scope := ""
	if strings.TrimSpace(m.agent.CurrentScope()) == string(app.ScopeMachine) {
		scope = "scope: machine"
	}

	// The tool set sits away from the model, where a bare "default" next to a
	// model name read as part of the selection. Root goes last because it is
	// the one part that gets truncated, which keeps the rest at a stable width.
	contextStatus := compactContextStatus(m.sessionStatus.ContextReport)
	imageStatus := ""
	if m.sessionStatus.ImageDelivery == agent.ImageDeliveryRejected {
		imageStatus = "images omitted"
	}
	quotaStatus := compactAccountQuota(m.agent.AccountQuotas().Weekly)
	if visibleLen(compactFooterParts(model, contextStatus, quotaStatus, toolSet, scope, imageStatus)) > m.contentWidth() {
		quotaStatus = ""
	}
	beforeRoot := compactFooterParts(
		model,
		contextStatus,
		quotaStatus,
		toolSet,
		scope,
		imageStatus,
	)
	root := sanitizeTerminalText(strings.TrimSpace(m.config.Root))
	root = truncateFooterRoot(root, beforeRoot, "", m.contentWidth())

	parts := []string{model, contextStatus, quotaStatus, toolSet, scope, imageStatus, root}
	rendered := make([]string, 0, len(parts))
	for index, part := range parts {
		part = sanitizeTerminalText(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		style := m.mutedStyle
		if index == 1 && contextUsagePercent(m.sessionStatus.ContextReport) >= footerContextWarningPercent {
			style = m.warningStyle
		} else if index == 4 && scope != "" {
			style = m.warningStyle
		} else if index == 5 && imageStatus != "" {
			style = m.warningStyle
		}
		rendered = append(rendered, style.Render(part))
	}
	return strings.Join(rendered, m.mutedStyle.Render(footerSeparator))
}

func compactFooterParts(parts ...string) string {
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = sanitizeTerminalText(strings.TrimSpace(part)); part != "" {
			result = append(result, part)
		}
	}
	return strings.Join(result, footerSeparator)
}

func truncateFooterRoot(root, before, after string, width int) string {
	if root == "" {
		return ""
	}
	full := compactFooterParts(before, root, after)
	if visibleLen(full) <= width {
		return root
	}
	fixed := compactFooterParts(before, after)
	available := width - visibleLen(fixed)
	if fixed != "" {
		available -= visibleLen(footerSeparator)
	}
	if available <= 0 {
		return ""
	}
	return truncateMiddle(root, available)
}

func truncateMiddle(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if visibleLen(value) <= width {
		return value
	}
	if width == 1 {
		return "…"
	}
	contentWidth := width - 1
	leftWidth := (contentWidth + 1) / 2
	rightWidth := contentWidth - leftWidth
	left := ansi.Truncate(value, leftWidth, "")
	right := ""
	if rightWidth > 0 {
		right = ansi.TruncateLeft(value, visibleLen(value)-rightWidth, "")
	}
	return left + "…" + right
}

func compactContextStatus(report agent.ContextReport) string {
	if report.Window <= 0 {
		return ""
	}
	return "ctx " + contextPercentLabel(report)
}

func contextPercentLabel(report agent.ContextReport) string {
	percent := contextUsagePercent(report)
	if percent == 0 && report.TotalInputTokens > 0 {
		// Rounding to zero beside a visible token count reads as a
		// contradiction, so a used-but-tiny context says so directly.
		return "<1%"
	}
	return fmt.Sprintf("~%d%%", percent)
}

func contextUsagePercent(report agent.ContextReport) int {
	if report.Window <= 0 {
		return 0
	}
	limit := report.CompactionThreshold
	if limit <= 0 {
		limit = report.InputLimit
	}
	if limit <= 0 {
		limit = report.Window
	}
	return int(float64(max(0, report.TotalInputTokens))*100/float64(limit) + 0.5)
}

func formatTokenCount(tokens int) string {
	tokens = max(0, tokens)
	if tokens < 1_000 {
		return strconv.Itoa(tokens)
	}
	divisor, suffix := 1_000, "k"
	switch {
	case tokens >= 999_950_000:
		divisor, suffix = 1_000_000_000, "b"
	case tokens >= 999_950:
		divisor, suffix = 1_000_000, "m"
	}
	value := float64(tokens) / float64(divisor)
	formatted := strconv.FormatFloat(value, 'f', 1, 64)
	formatted = strings.TrimSuffix(formatted, ".0")
	return formatted + suffix
}
