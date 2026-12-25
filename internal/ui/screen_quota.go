package ui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/levmv/skot/app"
)

type accountQuotaUpdatedMsg struct{}
type accountQuotaTickMsg struct{}

func (m screenModel) refreshAccountQuota() tea.Cmd {
	client, ctx := m.agent, m.ctx
	return func() tea.Msg {
		// The application throttles network requests. Checking more often lets
		// login/model changes appear promptly and expired observations disappear.
		_ = client.RefreshAccountQuota(ctx)
		return accountQuotaUpdatedMsg{}
	}
}

func compactAccountQuota(quota app.AccountQuota) string {
	if quota.Window != 7*24*time.Hour {
		return ""
	}
	return "week " + quotaRemaining(quota)
}

func quotaRemaining(quota app.AccountQuota) string {
	if quota.RemainingPercent > 0 && quota.RemainingPercent < 1 {
		return "<1% left"
	}
	return fmt.Sprintf("%d%% left", int(quota.RemainingPercent))
}

func formatAccountQuotas(quotas app.AccountQuotas, now time.Time) string {
	row := func(label string, quota app.AccountQuota) string {
		if quota.Window == 0 || !quota.ResetsAt.After(now) {
			return ""
		}
		return statusRow(label, quotaRemaining(quota)+" · resets in "+quotaResetTime(quota.ResetsAt.Sub(now)))
	}
	return row("5 hours", quotas.FiveHour) + row("Weekly", quotas.Weekly)
}

func quotaResetTime(remaining time.Duration) string {
	hours, minutes := remaining/time.Hour, remaining/time.Minute
	switch {
	case hours >= 24:
		return fmt.Sprintf("%dd %dh", hours/24, hours%24)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes%60)
	case minutes > 0:
		return fmt.Sprintf("%dm", minutes)
	default:
		return "<1m"
	}
}
