package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		return m.handleWheel(msg.X, msg.Y, -1)
	case tea.MouseButtonWheelDown:
		return m.handleWheel(msg.X, msg.Y, 1)
	case tea.MouseButtonLeft:
		if msg.Action == tea.MouseActionPress {
			return m.handleLeftClick(msg.X, msg.Y)
		}
	}
	return m, nil
}

func (m Model) handleWheel(x, y, delta int) (tea.Model, tea.Cmd) {
	leftW, _, bodyH := m.paneDimensions()
	if y < 1 || y > bodyH {
		return m, nil
	}
	w := m.effectiveWidth()
	inTasks := (w >= 90 && x < leftW) || (w < 90 && (m.focus == focusTasks || m.focus == focusFilter))
	if inTasks {
		return m.moveTask(delta)
	}
	if delta < 0 {
		m.detailVP.LineUp(3)
		if m.tab == tabActivity {
			m.followLog = false
		}
	} else {
		m.detailVP.LineDown(3)
	}
	return m, nil
}

func (m Model) handleLeftClick(x, y int) (tea.Model, tea.Cmd) {
	leftW, rightW, bodyH := m.paneDimensions()
	footerY := 1 + bodyH + m.logDrawerHeight()
	if y == footerY {
		return m.handleFooterClick(x)
	}
	if y < 1 || y > bodyH {
		return m, nil
	}
	w := m.effectiveWidth()
	if w < 90 {
		if m.focus == focusTasks || m.focus == focusFilter {
			return m.handleTasksClick(w, bodyH, y, true)
		}
		return m.handleDetailClick(0, rightW, x, y)
	}
	if x < leftW {
		return m.handleTasksClick(leftW, bodyH, y, false)
	}
	return m.handleDetailClick(leftW, rightW, x, y)
}

func (m Model) handleTasksClick(paneW, bodyH, y int, narrow bool) (tea.Model, tea.Cmd) {
	if m.focus == focusReply {
		m.replyBox.Blur()
		m.focus = focusTasks
		m.resizeComponents()
	} else if m.focus != focusFilter {
		m.focus = focusTasks
	}
	// Body starts at Y=1 (border), title is Y=2, optional filter box is Y=3.
	headerLines := 1
	if m.focus == focusFilter {
		headerLines = 2
	}
	listStartY := 2 + headerLines
	idx := y - listStartY
	if idx < 0 {
		return m, nil
	}
	innerW := max(16, paneW-4)
	avail := max(1, (bodyH-2)-headerLines)
	lines := m.taskDisplayLines(innerW, avail)
	if idx >= len(lines) || lines[idx].rowIdx < 0 {
		return m, nil
	}
	target := lines[idx].rowIdx
	if narrow && target == m.selectedIdx {
		m.focus = focusDetail
		return m, nil
	}
	return m.selectTaskIndex(target)
}

func (m Model) handleDetailClick(rightStartX, _, x, y int) (tea.Model, tea.Cmd) {
	tabBarY := 2 + m.detailHeaderHeight()
	if y == tabBarY {
		if tab, ok := m.hitTestTab(rightStartX+2, x); ok {
			if m.focus == focusReply {
				m.replyBox.Blur()
				m.focus = focusDetail
				m.resizeComponents()
			} else {
				m.focus = focusDetail
			}
			return m.switchTab(tab)
		}
	}
	vpStartY := tabBarY + 1
	vpEndY := vpStartY + m.detailVP.Height - 1
	if m.focus == focusReply && y > vpEndY {
		return m, nil
	}
	if m.focus == focusReply {
		m.replyBox.Blur()
		m.focus = focusDetail
		m.resizeComponents()
	} else {
		m.focus = focusDetail
	}
	if m.tab == tabActivity && y >= vpStartY && y <= vpEndY {
		return m.handleActivityRowClick((y - vpStartY) + m.detailVP.YOffset)
	}
	return m, nil
}

func (m Model) hitTestTab(startX, clickX int) (detailTab, bool) {
	curX := startX
	for _, t := range m.tabItems() {
		w := lipgloss.Width(m.theme.tabInactive.Render(t.label))
		if clickX >= curX && clickX < curX+w {
			return t.id, true
		}
		curX += w
	}
	return tabOverview, false
}

func (m Model) handleActivityRowClick(contentLine int) (tea.Model, tea.Cmd) {
	// Line 0 is the "TASK RUNS" / "ALL FACTORY RUNS" header; lines 1..limit are run rows.
	runs := m.visibleRuns()
	idx := contentLine - 1
	if idx < 0 || idx >= min(len(runs), 6) {
		return m, nil
	}
	m.selectedRunID = runs[idx].RunID
	m.tailer.Target(m.selectedRunID, m.opts.Backend.RunLogPath(m.selectedRunID))
	m.pollRunLog()
	m.refreshDetailViewport(m.followLog)
	return m, nil
}

func (m Model) handleFooterClick(x int) (tea.Model, tea.Cmd) {
	// Footer has Padding(0, 1), so labels begin at X=1 separated by "  ".
	curX := 1
	for _, a := range m.footerActions() {
		w := lipgloss.Width(a.label)
		if x >= curX && x < curX+w {
			return m.triggerFooterAction(a.key)
		}
		curX += w + 2
	}
	return m, nil
}

func (m Model) triggerFooterAction(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "":
		return m, nil
	case "ctrl+c":
		return m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlC})
	case "ctrl+s":
		return m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlS})
	case "esc":
		return m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	case "enter":
		return m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	case "tab":
		return m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	default:
		return m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	}
}

func (m Model) effectiveWidth() int {
	if m.width <= 0 {
		return 100
	}
	return m.width
}
