package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type theme struct {
	header      lipgloss.Style
	footer      lipgloss.Style
	pane        lipgloss.Style
	paneFocused lipgloss.Style
	title       lipgloss.Style
	muted       lipgloss.Style
	accent      lipgloss.Style
	selected    lipgloss.Style
	stageHead   lipgloss.Style
	tabActive   lipgloss.Style
	tabInactive lipgloss.Style
	ok          lipgloss.Style
	warn        lipgloss.Style
	danger      lipgloss.Style
	callout     lipgloss.Style
	replyBox    lipgloss.Style
}

func newTheme() theme {
	accent := lipgloss.Color("39")
	muted := lipgloss.Color("244")
	border := lipgloss.Color("238")
	green := lipgloss.Color("42")
	amber := lipgloss.Color("214")
	red := lipgloss.Color("196")
	return theme{
		header:      lipgloss.NewStyle().Bold(true).Padding(0, 1).Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")),
		footer:      lipgloss.NewStyle().Padding(0, 1).Foreground(muted),
		pane:        lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1),
		paneFocused: lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1),
		title:       lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")),
		muted:       lipgloss.NewStyle().Foreground(muted),
		accent:      lipgloss.NewStyle().Foreground(accent).Bold(true),
		selected:    lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("24")).Foreground(lipgloss.Color("255")),
		stageHead:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("250")),
		tabActive:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("255")).Background(lipgloss.Color("24")).Padding(0, 1),
		tabInactive: lipgloss.NewStyle().Foreground(muted).Padding(0, 1),
		ok:          lipgloss.NewStyle().Foreground(green).Bold(true),
		warn:        lipgloss.NewStyle().Foreground(amber).Bold(true),
		danger:      lipgloss.NewStyle().Foreground(red).Bold(true),
		callout:     lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(amber).Padding(0, 1),
		replyBox:    lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 1),
	}
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return "…"
	}
	return string(r[:maxLen-1]) + "…"
}

func formatAgeMinutes(mins float64) string {
	if mins <= 0 {
		return ""
	}
	return formatDuration(time.Duration(mins * float64(time.Minute)))
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		m := int(d.Minutes())
		s := int(d.Seconds()) % 60
		if m >= 10 || s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm%ds", m, s)
	case d < 24*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	default:
		days := int(d.Hours()) / 24
		h := int(d.Hours()) % 24
		return fmt.Sprintf("%dd%dh", days, h)
	}
}

func formatUsage(u core.RunUsage) string {
	var parts []string
	if u.InputTokens > 0 || u.OutputTokens > 0 {
		parts = append(parts, fmt.Sprintf("in:%d out:%d", u.InputTokens, u.OutputTokens))
	}
	if u.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.3f", u.CostUSD))
	}
	return strings.Join(parts, " ")
}

func (th theme) runStateBadge(state string) string {
	switch core.RunState(state) {
	case core.RunStateRunning, core.RunStatePending:
		return th.ok.Render("● " + state)
	case core.RunStateSucceeded:
		return th.ok.Render("✓ " + state)
	case core.RunStateFailed, core.RunStateLost:
		return th.danger.Render("✗ " + state)
	case core.RunStateCancelled:
		return th.warn.Render("◌ " + state)
	default:
		return th.muted.Render(state)
	}
}
