package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

// View renders the full terminal UI frame.
func (m Model) View() string {
	w := m.width
	if w <= 0 {
		w = 100
	}
	h := m.height
	if h <= 0 {
		h = 30
	}

	header := m.renderHeader(w)
	footer := m.renderFooter(w)
	leftW, rightW, bodyH := m.paneDimensions()

	var body string
	if w < 90 {
		if m.focus == focusTasks || m.focus == focusFilter {
			body = m.renderTasksPane(w, bodyH)
		} else {
			body = m.renderDetailPane(w, bodyH)
		}
	} else {
		left := m.renderTasksPane(leftW, bodyH)
		right := m.renderDetailPane(rightW, bodyH)
		body = lipgloss.JoinHorizontal(lipgloss.Top, left, right)
	}

	parts := []string{header, body}
	if m.showLogs {
		parts = append(parts, m.renderDaemonLogs(w, m.logDrawerHeight()))
	}
	parts = append(parts, footer)
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m Model) leftWidth() int {
	w := m.width
	if w <= 0 {
		w = 100
	}
	lw := w * 34 / 100
	if lw < 30 {
		lw = 30
	}
	if lw > 44 {
		lw = 44
	}
	return lw
}

func (m Model) logDrawerHeight() int {
	if !m.showLogs {
		return 0
	}
	if m.height > 34 {
		return 8
	}
	return 6
}

func (m Model) paneDimensions() (leftW, rightW, bodyH int) {
	w, h := m.width, m.height
	if w <= 0 {
		w = 100
	}
	if h <= 0 {
		h = 30
	}
	leftW = m.leftWidth()
	if w < 90 {
		leftW = w
		rightW = w
	} else {
		rightW = max(30, w-leftW)
	}
	// 1 line header + 1 line footer + optional daemon log drawer.
	bodyH = max(8, h-2-m.logDrawerHeight())
	return leftW, rightW, bodyH
}

func (m Model) renderHeader(width int) string {
	name := m.factory.Name
	if name == "" {
		name = "factory"
	}
	surf := m.factory.Surface
	if surf == "" {
		surf = m.status.Surface
	}
	var stateStr string
	switch {
	case m.stopping:
		stateStr = m.theme.warn.Render("◌ stopping…")
	case m.halted.Halted:
		stateStr = m.theme.danger.Render("■ HALTED")
	case m.status.Running || (m.opts.StopDaemon != nil && !m.daemonExited):
		stateStr = m.theme.ok.Render("● running")
	default:
		stateStr = m.theme.muted.Render("○ stopped")
	}

	activeCount := m.activeRunCount()
	replyCount := m.needsReplyCount()
	stats := fmt.Sprintf("tasks:%d  active:%d", m.tasks.Total, activeCount)
	if replyCount > 0 {
		stats += "  " + m.theme.warn.Render(fmt.Sprintf("reply:%d", replyCount))
	}
	if m.tasks.Overdue > 0 {
		stats += "  " + m.theme.danger.Render(fmt.Sprintf("overdue:%d", m.tasks.Overdue))
	}
	line := fmt.Sprintf("%s [%s]  %s  %s", name, surf, stateStr, stats)
	if m.toast != "" {
		st := m.theme.accent
		if m.toastErr {
			st = m.theme.danger
		}
		line += "  ·  " + st.Render(m.toast)
	} else if m.loadErr != "" {
		line += "  ·  " + m.theme.danger.Render(truncate(m.loadErr, 40))
	}
	return m.theme.header.Width(width).Render(line)
}

type footerAction struct {
	label string
	key   string
}

func (m Model) footerActions() []footerAction {
	switch {
	case m.stopping:
		return []footerAction{
			{label: "Stopping active runs…", key: ""},
			{label: "[Ctrl+C] force quit", key: "ctrl+c"},
		}
	case m.focus == focusReply:
		return []footerAction{
			{label: "[Ctrl+S] send reply", key: "ctrl+s"},
			{label: "[Esc] cancel", key: "esc"},
		}
	case m.focus == focusFilter:
		return []footerAction{
			{label: "[Enter] apply filter", key: "enter"},
			{label: "[Esc] clear", key: "esc"},
			{label: "(reply, active, overdue, stage or id)", key: ""},
		}
	default:
		quitLabel := "[q] quit"
		if m.opts.StopDaemon != nil && !m.daemonExited {
			quitLabel = "[q] stop"
		}
		return []footerAction{
			{label: "[↑/↓] task", key: ""},
			{label: "[Tab] pane", key: "tab"},
			{label: "[r] reply", key: "r"},
			{label: "[a] all runs", key: "a"},
			{label: "[l] logs", key: "l"},
			{label: "[/] filter", key: "/"},
			{label: "[h] halt", key: "h"},
			{label: "[R] refresh", key: "R"},
			{label: quitLabel, key: "q"},
		}
	}
}

func (m Model) renderFooter(width int) string {
	actions := m.footerActions()
	parts := make([]string, 0, len(actions))
	for _, a := range actions {
		parts = append(parts, a.label)
	}
	hint := strings.Join(parts, "  ")
	return m.theme.footer.Width(width).Render(truncate(hint, max(20, width-2)))
}

func (m Model) renderTasksPane(width, height int) string {
	innerW := max(16, width-4)
	innerH := max(4, height-2)

	var lines []string
	title := fmt.Sprintf("TASKS (%d)", len(m.rows))
	if m.filterText != "" && m.focus != focusFilter {
		title += "  filter:" + truncate(m.filterText, 12)
	}
	lines = append(lines, m.theme.title.Render(title))
	if m.focus == focusFilter {
		lines = append(lines, m.filterBox.View())
	}

	avail := max(1, innerH-len(lines))
	for _, dl := range m.taskDisplayLines(innerW, avail) {
		lines = append(lines, dl.text)
	}

	st := m.theme.pane
	if m.focus == focusTasks || m.focus == focusFilter {
		st = m.theme.paneFocused
	}
	return st.Width(width - 2).Height(height - 2).Render(strings.Join(lines, "\n"))
}

type taskDispLine struct {
	text   string
	rowIdx int // -1 for stage headers or empty-state messages
}

func (m Model) taskDisplayLines(innerW, maxLines int) []taskDispLine {
	if len(m.rows) == 0 {
		if len(m.tasks.Errors) > 0 {
			return []taskDispLine{{text: m.theme.danger.Render(truncate(m.tasks.Errors[0], innerW)), rowIdx: -1}}
		}
		return []taskDispLine{{text: m.theme.muted.Render("No active tasks"), rowIdx: -1}}
	}

	activeSet := m.activeTaskSet()
	var all []taskDispLine
	lastStage := ""
	selectedLine := 0
	for i, row := range m.rows {
		if row.card.Stage != lastStage {
			lastStage = row.card.Stage
			kind := m.stageKind(row.card.Stage)
			head := strings.ToUpper(row.card.Stage)
			if kind != "" {
				head += " (" + kind + ")"
			}
			all = append(all, taskDispLine{text: m.theme.stageHead.Render("▾ " + truncate(head, innerW-2)), rowIdx: -1})
		}
		if i == m.selectedIdx {
			selectedLine = len(all)
		}
		all = append(all, taskDispLine{
			text:   m.formatTaskRow(row.card, activeSet[row.key], i == m.selectedIdx, innerW),
			rowIdx: i,
		})
	}

	start := 0
	if selectedLine >= maxLines {
		start = selectedLine - maxLines + 1
	}
	if start+maxLines > len(all) {
		start = max(0, len(all)-maxLines)
	}
	end := min(len(all), start+maxLines)
	return all[start:end]
}

func (m Model) formatTaskRow(c ui.TaskCard, isActive, isSel bool, width int) string {
	var badges []string
	if isActive {
		badges = append(badges, "⚡")
	}
	if c.NeedsReply {
		badges = append(badges, "?")
	}
	if c.Overdue {
		badges = append(badges, "!")
	}
	if c.PR != nil {
		switch c.PR.CI {
		case "green", "success", "passed":
			badges = append(badges, "✓")
		case "red", "failure", "failed":
			badges = append(badges, "✗")
		}
	}
	suffix := ""
	if len(badges) > 0 {
		suffix = " " + strings.Join(badges, "")
	}
	prefix := "  "
	if isSel {
		prefix = "▸ "
	}
	label := fmt.Sprintf("%s#%s %s", prefix, c.ID, c.Title)
	maxMain := max(8, width-lipgloss.Width(suffix))
	line := truncate(label, maxMain) + suffix
	if isSel {
		return m.theme.selected.Width(width).Render(line)
	}
	return line
}

func (m Model) renderDaemonLogs(width, height int) string {
	innerH := max(1, height-2)
	innerW := max(16, width-4)
	header := m.theme.title.Render("DAEMON LOGS")
	avail := max(1, innerH-1)
	var body []string
	body = append(body, header)
	if len(m.logLines) == 0 {
		body = append(body, m.theme.muted.Render("(no daemon log entries yet)"))
	} else {
		start := max(0, len(m.logLines)-avail)
		for _, l := range m.logLines[start:] {
			body = append(body, m.theme.muted.Render(truncate(l, innerW)))
		}
	}
	return m.theme.pane.Width(width - 2).Height(height - 2).Render(strings.Join(body, "\n"))
}

func (m Model) activeRunCount() int {
	n := 0
	for _, r := range m.runs {
		if isActiveState(r.State) {
			n++
		}
	}
	if n == 0 && m.status.ActiveRuns > 0 {
		return m.status.ActiveRuns
	}
	return n
}

func (m Model) needsReplyCount() int {
	n := 0
	for _, g := range m.tasks.Stages {
		for _, c := range g.Tasks {
			if c.NeedsReply {
				n++
			}
		}
	}
	return n
}

func (m Model) stageKind(stage string) string {
	for _, s := range m.factory.Stages {
		if s.Name == stage {
			return s.Kind
		}
	}
	return ""
}
