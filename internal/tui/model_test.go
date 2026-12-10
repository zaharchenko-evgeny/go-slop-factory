package tui

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

type fakeBackend struct {
	snap       Snapshot
	details    map[string]ui.TaskDetail
	nextByStg  map[string][]ui.NextTransition
	logPaths   map[string]string
	canReply   bool
	canHalt    bool
	replyCalls []string
	replyErr   error
	halted     bool
}

func (f *fakeBackend) LoadSnapshot(context.Context) Snapshot { return f.snap }

func (f *fakeBackend) LoadRuns(context.Context) ([]ui.RunView, core.SurfaceStatus, core.HaltState, error) {
	return f.snap.Runs, f.snap.Status, core.HaltState{Halted: f.halted}, nil
}

func (f *fakeBackend) LoadTaskDetail(_ context.Context, tracker, id string) (ui.TaskDetail, error) {
	return f.details[tracker+"/"+id], nil
}

func (f *fakeBackend) NextStates(stage, _ string) []ui.NextTransition {
	return f.nextByStg[stage]
}

func (f *fakeBackend) CanReply(string) bool { return f.canReply }

func (f *fakeBackend) Reply(_ context.Context, _, tracker, id, body string) (ReplyOutcome, error) {
	f.replyCalls = append(f.replyCalls, tracker+":"+id+":"+body)
	if f.replyErr != nil {
		return ReplyOutcome{}, f.replyErr
	}
	return ReplyOutcome{Tracker: tracker, ID: id, CommentID: "c99", Author: "alice", Queued: true}, nil
}

func (f *fakeBackend) CanHalt() bool { return f.canHalt }

func (f *fakeBackend) ToggleHalt(_ context.Context, currentlyHalted bool) (core.HaltState, error) {
	f.halted = !currentlyHalted
	return core.HaltState{Halted: f.halted}, nil
}

func (f *fakeBackend) RunLogPath(runID string) string { return f.logPaths[runID] }

func runCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if msg == nil {
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			m = runCmd(t, m, sub)
		}
		return m
	}
	nm, next := m.Update(msg)
	m = nm.(Model)
	if next != nil {
		// Execute one level of follow-up detail/snapshot fetches, skipping tickers.
		switch msg.(type) {
		case snapshotMsg, detailMsg, replyDoneMsg, haltDoneMsg:
			m = runCmd(t, m, next)
		}
	}
	return m
}

func sampleBackend(t *testing.T) *fakeBackend {
	t.Helper()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	logFile := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(logFile, []byte("step 1: reading files\nstep 2: tests pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	asked := askkit.FormatAskComment(askkit.AskMarker{ID: "ask-1", At: now.Format(time.RFC3339), Node: "intake"}, "Which cache backend?")
	return &fakeBackend{
		canReply: true,
		canHalt:  true,
		logPaths: map[string]string{"run-1": logFile},
		snap: Snapshot{
			Factory: ui.FactoryInfo{
				Name:    "demo",
				Surface: "local",
				Stages: []ui.StageInfo{
					{Name: "needs-answers", Kind: "waiting", Wait: "task.last_human_comment_after_bot"},
					{Name: "in-dev", Kind: "working", Owner: "implement", TimeoutMinutes: 60},
				},
			},
			Status: core.SurfaceStatus{Surface: "local", Running: true, ActiveRuns: 1},
			Tasks: ui.TasksInfo{
				Total: 2,
				Stages: []ui.StageGroup{
					{
						Stage: "needs-answers",
						Kind:  "waiting",
						Tasks: []ui.TaskCard{
							{Tracker: "local", ID: "42", Environment: "main", Title: "Fix cache", Stage: "needs-answers", NeedsReply: true},
						},
					},
					{
						Stage: "in-dev",
						Kind:  "working",
						Tasks: []ui.TaskCard{
							{Tracker: "local", ID: "43", Environment: "main", Title: "Add metrics", Stage: "in-dev"},
						},
					},
				},
			},
			Runs: []ui.RunView{
				{
					RunID: "run-1", Tracker: "local", TaskID: "43", Node: "implement",
					Agent: "dev", Model: "sonnet", State: string(core.RunStateRunning),
					StartedAt: now.Add(-2 * time.Minute),
				},
			},
		},
		details: map[string]ui.TaskDetail{
			"local/42": {
				Task: core.TaskFacts{Tracker: "local", ID: "42", Title: "Fix cache", Stage: "needs-answers"},
				Body: "Cache misses on restart.",
				Comments: []trackerkit.Comment{
					{ID: "c1", Author: "bot", IsBot: true, Body: asked, CreatedAt: now},
				},
			},
			"local/43": {
				Task: core.TaskFacts{Tracker: "local", ID: "43", Title: "Add metrics", Stage: "in-dev"},
				Runs: []ui.RunView{{RunID: "run-1", Tracker: "local", TaskID: "43", Node: "implement", State: string(core.RunStateRunning)}},
			},
		},
		nextByStg: map[string][]ui.NextTransition{
			"needs-answers": {
				{Kind: "wait", Trigger: "wait", Condition: "task.last_human_comment_after_bot"},
				{Kind: "rule", Trigger: "comment.by_person", Target: "in-dev", RuleID: "resume"},
			},
			"in-dev": {
				{Kind: "outcome", Trigger: "done", Target: "in-review", Node: "implement"},
			},
		},
	}
}

func TestModelNavigationNextStatesActivityAndReply(t *testing.T) {
	fb := sampleBackend(t)
	logs := NewLogBuffer(10)
	logs.Append("12:00:00 INFO daemon started")

	m := NewModel(Options{
		Backend: fb,
		Logs:    logs,
		Now:     func() time.Time { return time.Date(2026, 12, 9, 12, 2, 0, 0, time.UTC) },
	})
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = nm.(Model)
	m = runCmd(t, m, m.cmdLoadSnapshot())

	view := m.View()
	if !strings.Contains(view, "Fix cache") || !strings.Contains(view, "in-dev") {
		t.Fatalf("overview missing task/next-state:\n%s", view)
	}

	// Open Comments tab -> sees open question callout.
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m = nm.(Model)
	if !strings.Contains(m.View(), "Which cache backend?") {
		t.Fatalf("comments tab missing open question:\n%s", m.View())
	}

	// Press r, type a reply, submit with ctrl+s.
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	m = nm.(Model)
	for _, ch := range "Use Redis" {
		nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ch}})
		m = nm.(Model)
	}
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	m = runCmd(t, nm.(Model), cmd)
	if len(fb.replyCalls) != 1 || fb.replyCalls[0] != "local:42:Use Redis" {
		t.Fatalf("replyCalls = %v, want [local:42:Use Redis]", fb.replyCalls)
	}

	// Move to second task (#43) and open Activity tab -> sees tailed output.log.
	nm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = runCmd(t, nm.(Model), cmd)
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	m = nm.(Model)
	if !strings.Contains(m.View(), "step 2: tests pass") {
		t.Fatalf("activity tab missing live log output:\n%s", m.View())
	}

	// Toggle daemon logs drawer (l) and verify captured log appears.
	nm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	m = nm.(Model)
	m = runCmd(t, m, m.cmdLoadRuns())
	if !strings.Contains(m.View(), "daemon started") {
		t.Fatalf("daemon log drawer missing captured log:\n%s", m.View())
	}

	// Toggle halt (h).
	nm, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	m = runCmd(t, nm.(Model), cmd)
	if !m.halted.Halted || !strings.Contains(m.View(), "HALTED") {
		t.Fatalf("expected HALTED state after pressing h")
	}
}

func TestGracefulAndForcedDaemonStop(t *testing.T) {
	fb := sampleBackend(t)
	stopCalled := 0
	forceCalled := 0
	doneCh := make(chan error, 1)
	m := NewModel(Options{
		Backend:    fb,
		DaemonDone: doneCh,
		StopDaemon: func() { stopCalled++ },
		ForceStop:  func() { forceCalled++ },
	})

	// First q triggers StopDaemon without quitting immediately.
	nm, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	m = nm.(Model)
	if !m.stopping || stopCalled != 1 || cmd != nil {
		t.Fatalf("first q: stopping=%v stopCalled=%d cmd=%v", m.stopping, stopCalled, cmd)
	}

	// Daemon exit completes shutdown with tea.Quit.
	nm, cmd = m.Update(daemonExitMsg{err: nil})
	m = nm.(Model)
	if !m.daemonExited || cmd == nil {
		t.Fatalf("daemonExitMsg did not emit quit cmd")
	}

	// Second model: Ctrl+C twice calls ForceStop and quits immediately.
	m2 := NewModel(Options{
		Backend:    fb,
		DaemonDone: doneCh,
		StopDaemon: func() { stopCalled++ },
		ForceStop:  func() { forceCalled++ },
	})
	nm, _ = m2.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m2 = nm.(Model)
	nm, cmd = m2.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if forceCalled != 1 || cmd == nil {
		t.Fatalf("double ctrl+c: forceCalled=%d cmd=%v", forceCalled, cmd)
	}
}

func TestLogBufferAndTailer(t *testing.T) {
	buf := NewLogBuffer(3)
	restore := InstallSlogCapture(buf)
	defer restore()

	slog.Info("one", "k", 1)
	slog.Info("two")
	slog.Info("three")
	slog.Info("four")
	lines, rev := buf.Snapshot()
	if rev == 0 || len(lines) != 3 || !strings.Contains(lines[0], "two") || !strings.Contains(lines[2], "four") {
		t.Fatalf("buffer lines = %v (rev %d), want last 3", lines, rev)
	}

	p := filepath.Join(t.TempDir(), "output.log")
	if err := os.WriteFile(p, []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var tail LogTailer
	tail.Target("r1", p)
	changed, got, err := tail.Poll()
	if err != nil || !changed || got != "line1" {
		t.Fatalf("first poll = (%v, %q, %v)", changed, got, err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("line2\n")
	_ = f.Close()
	changed, got, err = tail.Poll()
	if err != nil || !changed || got != "line1\nline2" {
		t.Fatalf("second poll = (%v, %q, %v)", changed, got, err)
	}
}

func TestMouseClicksWheelAndFooterActions(t *testing.T) {
	fb := sampleBackend(t)
	m := NewModel(Options{
		Backend: fb,
		Now:     func() time.Time { return time.Date(2026, 12, 9, 12, 2, 0, 0, time.UTC) },
	})
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = nm.(Model)
	m = runCmd(t, m, m.cmdLoadSnapshot())

	if m.selectedKey != "local/42" {
		t.Fatalf("initial selectedKey = %q, want local/42", m.selectedKey)
	}

	// Click second task (#43): Y=3 is stage1 header, Y=4 is #42, Y=5 is stage2 header, Y=6 is #43.
	nm, cmd := m.Update(tea.MouseMsg{X: 5, Y: 6, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = runCmd(t, nm.(Model), cmd)
	if m.selectedKey != "local/43" {
		t.Fatalf("after clicking task #43, selectedKey = %q, want local/43", m.selectedKey)
	}

	// Wheel up over left pane moves back to #42.
	nm, cmd = m.Update(tea.MouseMsg{X: 5, Y: 6, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	m = runCmd(t, nm.(Model), cmd)
	if m.selectedKey != "local/42" {
		t.Fatalf("after wheel up over tasks, selectedKey = %q, want local/42", m.selectedKey)
	}

	// Click "2 Activity" tab in right pane (tabBarY = 2 + 3 = 5).
	leftW, _, bodyH := m.paneDimensions()
	tab1W := len("1 Overview") + 2 // Padding(0, 1)
	nm, _ = m.Update(tea.MouseMsg{X: leftW + 2 + tab1W + 2, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = nm.(Model)
	if m.tab != tabActivity || m.focus != focusDetail {
		t.Fatalf("after clicking Activity tab: tab=%v focus=%v", m.tab, m.focus)
	}

	// Esc in detail pane returns focus to tasks pane.
	nm, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = nm.(Model)
	if m.focus != focusTasks {
		t.Fatalf("after Esc in detail pane: focus=%v, want focusTasks", m.focus)
	}

	// Click "[l] logs" in footer bar (Y = 1 + bodyH).
	footerY := 1 + bodyH
	footerLine := m.renderFooter(120)
	logsX := strings.Index(footerLine, "[l] logs")
	if logsX < 0 {
		t.Fatalf("footer missing [l] logs: %q", footerLine)
	}
	nm, _ = m.Update(tea.MouseMsg{X: logsX + 1, Y: footerY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = nm.(Model)
	if !m.showLogs {
		t.Fatalf("clicking [l] logs in footer did not toggle showLogs")
	}

	// Click "[r] reply" in footer opens reply composer on Comments tab.
	footerY = 1 + m.logDrawerHeight()
	_, _, bodyH = m.paneDimensions()
	footerY += bodyH
	replyX := strings.Index(m.renderFooter(120), "[r] reply")
	nm, _ = m.Update(tea.MouseMsg{X: replyX + 1, Y: footerY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = nm.(Model)
	if m.focus != focusReply || m.tab != tabComments {
		t.Fatalf("clicking [r] reply: focus=%v tab=%v", m.focus, m.tab)
	}
}
