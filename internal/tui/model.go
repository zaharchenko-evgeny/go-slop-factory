package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

const (
	defaultSlowTick = 5 * time.Second
	defaultFastTick = 750 * time.Millisecond
)

type focusArea int

const (
	focusTasks focusArea = iota
	focusDetail
	focusReply
	focusFilter
)

type detailTab int

const (
	tabOverview detailTab = iota
	tabActivity
	tabComments
)

// Options configures a TUI Model.
type Options struct {
	Backend      Backend
	Logs         *LogBuffer
	DaemonDone   <-chan error
	StopDaemon   func()
	ForceStop    func()
	SlowInterval time.Duration
	FastInterval time.Duration
	Now          func() time.Time
}

type taskRow struct {
	card ui.TaskCard
	key  string
}

// Model is the Bubble Tea state machine for the factory TUI.
type Model struct {
	opts  Options
	theme theme
	now   func() time.Time

	width  int
	height int
	focus  focusArea
	tab    detailTab

	factory ui.FactoryInfo
	status  core.SurfaceStatus
	halted  core.HaltState
	tasks   ui.TasksInfo
	runs    []ui.RunView
	loadErr string

	rows          []taskRow
	selectedIdx   int
	selectedKey   string
	taskScroll    int
	detail        *ui.TaskDetail
	detailKey     string
	detailErr     string
	loadingDetail bool

	allRunsMode   bool
	selectedRunID string
	tailer        LogTailer
	runLogText    string
	followLog     bool

	showLogs   bool
	logLines   []string
	logRev     uint64
	detailVP   viewport.Model
	replyBox   textarea.Model
	filterBox  textinput.Model
	filterText string

	sendingReply bool
	stopping     bool
	daemonExited bool
	daemonErr    error
	toast        string
	toastErr     bool
	toastUntil   time.Time
}

// ---- async messages ----

type snapshotMsg struct{ snap Snapshot }
type fastTickMsg struct{}
type slowTickMsg struct{}
type runsMsg struct {
	runs   []ui.RunView
	status core.SurfaceStatus
	halted core.HaltState
	err    error
}
type detailMsg struct {
	key    string
	detail ui.TaskDetail
	err    error
}
type replyDoneMsg struct {
	res ReplyOutcome
	err error
}
type haltDoneMsg struct {
	state core.HaltState
	err   error
}
type daemonExitMsg struct{ err error }

// NewModel constructs an initialized Model from opts.
func NewModel(opts Options) Model {
	if opts.SlowInterval <= 0 {
		opts.SlowInterval = defaultSlowTick
	}
	if opts.FastInterval <= 0 {
		opts.FastInterval = defaultFastTick
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	rb := textarea.New()
	rb.Placeholder = "Type reply… (Ctrl+S to send, Esc to cancel)"
	rb.ShowLineNumbers = false
	rb.SetHeight(4)
	rb.CharLimit = 8192

	fb := textinput.New()
	fb.Placeholder = "Filter tasks (id, title, stage, env, reply, active)…"
	fb.CharLimit = 120

	return Model{
		opts:      opts,
		theme:     newTheme(),
		now:       nowFn,
		focus:     focusTasks,
		tab:       tabOverview,
		followLog: true,
		detailVP:  viewport.New(60, 16),
		replyBox:  rb,
		filterBox: fb,
	}
}

// DaemonErr returns any error reported when the managed daemon stopped.
func (m Model) DaemonErr() error { return m.daemonErr }

// Init launches the initial data load, refresh tickers, and optional daemon watcher.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.cmdLoadSnapshot(),
		tickAfter(m.opts.FastInterval, func() tea.Msg { return fastTickMsg{} }),
		tickAfter(m.opts.SlowInterval, func() tea.Msg { return slowTickMsg{} }),
	}
	if m.opts.DaemonDone != nil {
		cmds = append(cmds, waitDaemonCmd(m.opts.DaemonDone))
	}
	return tea.Batch(cmds...)
}

// Update handles Bubble Tea messages and returns the updated model and commands.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resizeComponents()
		m.refreshDetailViewport(false)
		return m, nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case snapshotMsg:
		return m.handleSnapshot(msg.snap)
	case runsMsg:
		return m.handleRuns(msg)
	case detailMsg:
		return m.handleDetail(msg)
	case replyDoneMsg:
		return m.handleReplyDone(msg)
	case haltDoneMsg:
		return m.handleHaltDone(msg)
	case daemonExitMsg:
		m.daemonExited = true
		m.daemonErr = msg.err
		if m.stopping || (msg.err != nil && !errors.Is(msg.err, context.Canceled)) {
			return m, tea.Quit
		}
		m.setToast("daemon stopped", false)
		return m, nil
	case fastTickMsg:
		return m.handleFastTick()
	case slowTickMsg:
		return m, tea.Batch(
			m.cmdLoadSnapshot(),
			tickAfter(m.opts.SlowInterval, func() tea.Msg { return slowTickMsg{} }),
		)
	}
	return m, nil
}

func (m Model) handleSnapshot(snap Snapshot) (tea.Model, tea.Cmd) {
	m.factory = snap.Factory
	m.status = snap.Status
	m.halted = snap.Halted
	m.tasks = snap.Tasks
	m.runs = snap.Runs
	m.loadErr = snap.Err
	m.rebuildRows()
	m.syncSelectedRun()
	m.pollRunLog()
	m.refreshDetailViewport(false)
	var cmds []tea.Cmd
	if row, ok := m.selectedRow(); ok && (!m.loadingDetail || m.detailKey != row.key) {
		m.loadingDetail = true
		cmds = append(cmds, m.cmdLoadDetail(row.card.Tracker, row.card.ID))
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleRuns(msg runsMsg) (tea.Model, tea.Cmd) {
	if msg.err == nil {
		m.runs = msg.runs
		m.status = msg.status
		m.halted = msg.halted
		m.syncSelectedRun()
	}
	changed := m.pollRunLog()
	if m.opts.Logs != nil {
		if lines, rev := m.opts.Logs.Snapshot(); rev != m.logRev {
			m.logLines, m.logRev = lines, rev
		}
	}
	if changed || m.tab == tabActivity {
		m.refreshDetailViewport(m.followLog && m.tab == tabActivity)
	}
	return m, nil
}

func (m Model) handleDetail(msg detailMsg) (tea.Model, tea.Cmd) {
	m.loadingDetail = false
	if msg.key != m.selectedKey {
		return m, nil
	}
	if msg.err != nil {
		m.detailErr = msg.err.Error()
		m.refreshDetailViewport(false)
		return m, nil
	}
	d := msg.detail
	m.detail = &d
	m.detailKey = msg.key
	m.detailErr = ""
	m.syncSelectedRun()
	m.pollRunLog()
	m.refreshDetailViewport(false)
	return m, nil
}

func (m Model) handleReplyDone(msg replyDoneMsg) (tea.Model, tea.Cmd) {
	m.sendingReply = false
	if msg.err != nil {
		m.setToast("reply failed: "+msg.err.Error(), true)
		return m, nil
	}
	state := "applied"
	if msg.res.Queued {
		state = "queued"
	}
	m.setToast(fmt.Sprintf("replied %s:%s (%s)", msg.res.Tracker, msg.res.ID, state), false)
	m.replyBox.Reset()
	m.replyBox.Blur()
	m.focus = focusTasks
	m.resizeComponents()
	var cmds []tea.Cmd
	cmds = append(cmds, m.cmdLoadSnapshot())
	if row, ok := m.selectedRow(); ok {
		cmds = append(cmds, m.cmdLoadDetail(row.card.Tracker, row.card.ID))
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleHaltDone(msg haltDoneMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.setToast("halt toggle failed: "+msg.err.Error(), true)
		return m, nil
	}
	m.halted = msg.state
	if msg.state.Halted {
		m.setToast("factory halted (mutations frozen)", false)
	} else {
		m.setToast("factory resumed", false)
	}
	return m, nil
}

func (m Model) handleFastTick() (tea.Model, tea.Cmd) {
	if m.toast != "" && m.now().After(m.toastUntil) {
		m.toast = ""
	}
	return m, tea.Batch(
		m.cmdLoadRuns(),
		tickAfter(m.opts.FastInterval, func() tea.Msg { return fastTickMsg{} }),
	)
}
