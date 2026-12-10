package tui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func (m *Model) setToast(text string, isErr bool) {
	m.toast = text
	m.toastErr = isErr
	m.toastUntil = m.now().Add(5 * time.Second)
}

func (m *Model) rebuildRows() {
	query := strings.ToLower(strings.TrimSpace(m.filterText))
	activeSet := m.activeTaskSet()
	var rows []taskRow
	for _, g := range m.tasks.Stages {
		for _, c := range g.Tasks {
			key := c.Tracker + "/" + c.ID
			if query != "" && !matchesFilter(c, activeSet[key], query) {
				continue
			}
			rows = append(rows, taskRow{card: c, key: key})
		}
	}
	m.rows = rows
	if len(rows) == 0 {
		m.selectedIdx = 0
		m.selectedKey = ""
		m.detail = nil
		m.detailKey = ""
		return
	}
	for i, r := range rows {
		if r.key == m.selectedKey {
			m.selectedIdx = i
			return
		}
	}
	if m.selectedIdx >= len(rows) {
		m.selectedIdx = len(rows) - 1
	}
	if m.selectedIdx < 0 {
		m.selectedIdx = 0
	}
	m.selectedKey = rows[m.selectedIdx].key
}

func matchesFilter(c ui.TaskCard, isActive bool, query string) bool {
	switch query {
	case "reply", "ask", "?":
		return c.NeedsReply
	case "active", "running":
		return isActive
	case "overdue", "!":
		return c.Overdue
	}
	hay := strings.ToLower(c.ID + " " + c.Title + " " + c.Stage + " " + c.Environment + " " + c.Tracker)
	return strings.Contains(hay, query)
}

func (m *Model) selectedRow() (taskRow, bool) {
	if len(m.rows) == 0 || m.selectedIdx < 0 || m.selectedIdx >= len(m.rows) {
		return taskRow{}, false
	}
	return m.rows[m.selectedIdx], true
}

func (m *Model) activeTaskSet() map[string]bool {
	out := map[string]bool{}
	for _, r := range m.runs {
		if isActiveState(r.State) {
			out[r.Tracker+"/"+r.TaskID] = true
		}
	}
	return out
}

func (m *Model) visibleRuns() []ui.RunView {
	if m.allRunsMode {
		return m.runs
	}
	row, ok := m.selectedRow()
	if !ok {
		return m.runs
	}
	var out []ui.RunView
	for _, r := range m.runs {
		if r.Tracker == row.card.Tracker && r.TaskID == row.card.ID {
			out = append(out, r)
		}
	}
	if len(out) == 0 && m.detail != nil && m.detailKey == row.key {
		return m.detail.Runs
	}
	return out
}

func (m *Model) syncSelectedRun() {
	runs := m.visibleRuns()
	if len(runs) == 0 {
		m.selectedRunID = ""
		m.tailer.Target("", "")
		m.runLogText = ""
		return
	}
	for _, r := range runs {
		if r.RunID == m.selectedRunID {
			m.tailer.Target(r.RunID, m.opts.Backend.RunLogPath(r.RunID))
			return
		}
	}
	pick := runs[0]
	for _, r := range runs {
		if isActiveState(r.State) {
			pick = r
			break
		}
	}
	m.selectedRunID = pick.RunID
	m.tailer.Target(pick.RunID, m.opts.Backend.RunLogPath(pick.RunID))
}

func (m *Model) pollRunLog() bool {
	changed, text, _ := m.tailer.Poll()
	if changed || m.runLogText != text {
		m.runLogText = text
		return true
	}
	return false
}

func (m *Model) resizeComponents() {
	_, rightW, bodyH := m.paneDimensions()
	innerW := max(20, rightW-4)
	vpH := max(5, bodyH-6)
	if m.focus == focusReply {
		vpH = max(3, vpH-7)
	}
	m.detailVP.Width = innerW
	m.detailVP.Height = vpH
	m.replyBox.SetWidth(max(20, innerW-4))
	m.filterBox.Width = max(12, m.leftWidth()-6)
}

func (m *Model) refreshDetailViewport(scrollBottom bool) {
	content := m.renderTabContent(max(20, m.detailVP.Width))
	m.detailVP.SetContent(content)
	if scrollBottom {
		m.detailVP.GotoBottom()
	}
}

func (m Model) cmdLoadSnapshot() tea.Cmd {
	b := m.opts.Backend
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return snapshotMsg{snap: b.LoadSnapshot(ctx)}
	}
}

func (m Model) cmdLoadRuns() tea.Cmd {
	b := m.opts.Backend
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runs, st, halted, err := b.LoadRuns(ctx)
		return runsMsg{runs: runs, status: st, halted: halted, err: err}
	}
}

func (m Model) cmdLoadDetail(tracker, id string) tea.Cmd {
	b := m.opts.Backend
	key := tracker + "/" + id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d, err := b.LoadTaskDetail(ctx, tracker, id)
		return detailMsg{key: key, detail: d, err: err}
	}
}

func (m Model) cmdSendReply(env, tracker, id, body string) tea.Cmd {
	b := m.opts.Backend
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := b.Reply(ctx, env, tracker, id, body)
		return replyDoneMsg{res: res, err: err}
	}
}

func (m Model) cmdToggleHalt(currentlyHalted bool) tea.Cmd {
	b := m.opts.Backend
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st, err := b.ToggleHalt(ctx, currentlyHalted)
		return haltDoneMsg{state: st, err: err}
	}
}

func tickAfter(d time.Duration, fn func() tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return fn() })
}

func waitDaemonCmd(ch <-chan error) tea.Cmd {
	return func() tea.Msg {
		err := <-ch
		return daemonExitMsg{err: err}
	}
}

func isActiveState(state string) bool {
	s := core.RunState(state)
	return s == core.RunStateRunning || s == core.RunStatePending
}
