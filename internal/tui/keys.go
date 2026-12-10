package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m.requestQuit(true)
	}
	switch m.focus {
	case focusReply:
		return m.handleReplyKey(msg)
	case focusFilter:
		return m.handleFilterKey(msg)
	default:
		return m.handleNormalKey(msg)
	}
}

func (m Model) handleReplyKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.replyBox.Blur()
		m.focus = focusTasks
		m.resizeComponents()
		m.refreshDetailViewport(false)
		return m, nil
	case "ctrl+s", "alt+enter":
		if m.sendingReply {
			return m, nil
		}
		row, ok := m.selectedRow()
		if !ok {
			m.setToast("no task selected", true)
			return m, nil
		}
		body := strings.TrimSpace(m.replyBox.Value())
		if body == "" {
			m.setToast("reply is empty", true)
			return m, nil
		}
		m.sendingReply = true
		m.setToast("sending reply…", false)
		return m, m.cmdSendReply(row.card.Environment, row.card.Tracker, row.card.ID, body)
	}
	var cmd tea.Cmd
	m.replyBox, cmd = m.replyBox.Update(msg)
	return m, cmd
}

func (m Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.filterText = ""
		m.filterBox.SetValue("")
		m.filterBox.Blur()
		m.focus = focusTasks
		m.rebuildRows()
		return m, m.loadSelectedDetailIfNeeded()
	case "enter":
		m.filterBox.Blur()
		m.focus = focusTasks
		return m, m.loadSelectedDetailIfNeeded()
	}
	var cmd tea.Cmd
	m.filterBox, cmd = m.filterBox.Update(msg)
	if m.filterBox.Value() != m.filterText {
		m.filterText = m.filterBox.Value()
		m.rebuildRows()
		return m, tea.Batch(cmd, m.loadSelectedDetailIfNeeded())
	}
	return m, cmd
}

func (m Model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q":
		return m.requestQuit(false)
	case "tab":
		if m.focus == focusTasks {
			m.focus = focusDetail
		} else {
			m.focus = focusTasks
		}
		return m, nil
	case "1":
		return m.switchTab(tabOverview)
	case "2":
		return m.switchTab(tabActivity)
	case "3":
		return m.switchTab(tabComments)
	case "l":
		m.showLogs = !m.showLogs
		m.resizeComponents()
		m.refreshDetailViewport(false)
		return m, nil
	case "a":
		m.allRunsMode = !m.allRunsMode
		m.tab = tabActivity
		m.syncSelectedRun()
		m.pollRunLog()
		m.refreshDetailViewport(m.followLog)
		return m, nil
	case "f":
		m.followLog = !m.followLog
		if m.followLog && m.tab == tabActivity {
			m.detailVP.GotoBottom()
		}
		return m, nil
	case "[", "]":
		return m.cycleRun(msg.String() == "]")
	case "/":
		m.focus = focusFilter
		m.filterBox.Focus()
		return m, nil
	case "r":
		return m.openReplyBox()
	case "h":
		if !m.opts.Backend.CanHalt() {
			m.setToast("surface does not support halt/resume", true)
			return m, nil
		}
		return m, m.cmdToggleHalt(m.halted.Halted)
	case "R":
		m.setToast("refreshing…", false)
		return m, m.cmdLoadSnapshot()
	}
	return m.handleNavKey(msg)
}

func (m Model) handleNavKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.focus == focusDetail {
		if msg.String() == "esc" {
			m.focus = focusTasks
			return m, nil
		}
		before := m.detailVP.YOffset
		var cmd tea.Cmd
		m.detailVP, cmd = m.detailVP.Update(msg)
		if m.tab == tabActivity && m.detailVP.YOffset < before {
			m.followLog = false
		}
		return m, cmd
	}
	switch msg.String() {
	case "up", "k":
		return m.moveTask(-1)
	case "down", "j":
		return m.moveTask(1)
	case "g", "home":
		return m.selectTaskIndex(0)
	case "G", "end":
		return m.selectTaskIndex(len(m.rows) - 1)
	case "enter":
		m.focus = focusDetail
		return m, nil
	case "pgup", "ctrl+u":
		m.detailVP.HalfViewUp()
		if m.tab == tabActivity {
			m.followLog = false
		}
		return m, nil
	case "pgdown", "ctrl+d":
		m.detailVP.HalfViewDown()
		return m, nil
	}
	return m, nil
}

func (m Model) switchTab(t detailTab) (tea.Model, tea.Cmd) {
	m.tab = t
	if t == tabActivity {
		m.syncSelectedRun()
		m.pollRunLog()
	}
	m.refreshDetailViewport(t == tabActivity && m.followLog)
	if t != tabActivity {
		m.detailVP.GotoTop()
	}
	return m, nil
}

func (m Model) moveTask(delta int) (tea.Model, tea.Cmd) {
	return m.selectTaskIndex(m.selectedIdx + delta)
}

func (m Model) selectTaskIndex(idx int) (tea.Model, tea.Cmd) {
	if len(m.rows) == 0 {
		return m, nil
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(m.rows) {
		idx = len(m.rows) - 1
	}
	if idx == m.selectedIdx && m.detailKey == m.rows[idx].key {
		return m, nil
	}
	m.selectedIdx = idx
	m.selectedKey = m.rows[idx].key
	m.selectedRunID = ""
	m.syncSelectedRun()
	m.pollRunLog()
	m.detailVP.GotoTop()
	m.refreshDetailViewport(m.tab == tabActivity && m.followLog)
	return m, m.loadSelectedDetailIfNeeded()
}

func (m *Model) loadSelectedDetailIfNeeded() tea.Cmd {
	row, ok := m.selectedRow()
	if !ok {
		return nil
	}
	if m.detailKey == row.key && m.detail != nil {
		return nil
	}
	m.loadingDetail = true
	return m.cmdLoadDetail(row.card.Tracker, row.card.ID)
}

func (m Model) cycleRun(next bool) (tea.Model, tea.Cmd) {
	runs := m.visibleRuns()
	if len(runs) <= 1 {
		return m, nil
	}
	idx := 0
	for i, r := range runs {
		if r.RunID == m.selectedRunID {
			idx = i
			break
		}
	}
	if next {
		idx = (idx + 1) % len(runs)
	} else {
		idx = (idx - 1 + len(runs)) % len(runs)
	}
	m.selectedRunID = runs[idx].RunID
	m.tailer.Target(m.selectedRunID, m.opts.Backend.RunLogPath(m.selectedRunID))
	m.pollRunLog()
	m.tab = tabActivity
	m.refreshDetailViewport(m.followLog)
	return m, nil
}

func (m Model) openReplyBox() (tea.Model, tea.Cmd) {
	row, ok := m.selectedRow()
	if !ok {
		m.setToast("select a task to reply", true)
		return m, nil
	}
	if !m.opts.Backend.CanReply(row.card.Tracker) {
		m.setToast("tracker "+row.card.Tracker+" does not support CLI replies", true)
		return m, nil
	}
	m.tab = tabComments
	m.focus = focusReply
	m.replyBox.Focus()
	m.resizeComponents()
	m.refreshDetailViewport(true)
	return m, nil
}

func (m Model) requestQuit(isCtrlC bool) (tea.Model, tea.Cmd) {
	if m.opts.StopDaemon == nil || m.daemonExited {
		return m, tea.Quit
	}
	if m.stopping {
		if isCtrlC {
			if m.opts.ForceStop != nil {
				m.opts.ForceStop()
			}
			return m, tea.Quit
		}
		return m, nil
	}
	m.stopping = true
	m.setToast("stopping daemon & active runs… (Ctrl+C again to force)", false)
	m.opts.StopDaemon()
	return m, nil
}
