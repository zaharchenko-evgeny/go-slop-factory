package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Snapshot is one full refresh of factory state, tasks, and runs.
type Snapshot struct {
	Factory ui.FactoryInfo
	Status  core.SurfaceStatus
	Halted  core.HaltState
	Tasks   ui.TasksInfo
	Runs    []ui.RunView
	Err     string
}

// ReplyOutcome summarizes one reply submitted from the TUI.
type ReplyOutcome struct {
	Tracker   string
	ID        string
	CommentID string
	Author    string
	Queued    bool
}

// Backend abstracts factory I/O so the TUI model stays pure and unit-testable.
type Backend interface {
	LoadSnapshot(ctx context.Context) Snapshot
	LoadRuns(ctx context.Context) ([]ui.RunView, core.SurfaceStatus, core.HaltState, error)
	LoadTaskDetail(ctx context.Context, tracker, id string) (ui.TaskDetail, error)
	NextStates(stage, env string) []ui.NextTransition
	CanReply(tracker string) bool
	Reply(ctx context.Context, env, tracker, id, body string) (ReplyOutcome, error)
	CanHalt() bool
	ToggleHalt(ctx context.Context, currentlyHalted bool) (core.HaltState, error)
	RunLogPath(runID string) string
}

// LiveBackendConfig configures LiveBackend.
type LiveBackendConfig struct {
	Def         core.Definition
	Workflow    *core.CompiledWorkflow
	Engine      *core.Engine
	Surface     core.Surface
	StateDir    *statekit.StateDir
	Journal     ui.RunJournal
	OpenJournal func() (ui.RunJournal, error)
}

// LiveBackend connects the TUI to a real factory Engine, Surface, StateDir, and RunJournal.
type LiveBackend struct {
	def         core.Definition
	cw          *core.CompiledWorkflow
	eng         *core.Engine
	surf        core.Surface
	sd          *statekit.StateDir
	openJournal func() (ui.RunJournal, error)

	mu           sync.Mutex
	journal      ui.RunJournal
	ownedJournal bool
}

// NewLiveBackend builds a Backend backed by a real factory instance.
func NewLiveBackend(cfg LiveBackendConfig) *LiveBackend {
	return &LiveBackend{
		def:         cfg.Def,
		cw:          cfg.Workflow,
		eng:         cfg.Engine,
		surf:        cfg.Surface,
		sd:          cfg.StateDir,
		journal:     cfg.Journal,
		openJournal: cfg.OpenJournal,
	}
}

// Close closes any lazily-opened journal owned by LiveBackend.
func (b *LiveBackend) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ownedJournal && b.journal != nil {
		_ = b.journal.Close()
		b.journal = nil
		b.ownedJournal = false
	}
}

func (b *LiveBackend) reader() *ui.Reader {
	b.mu.Lock()
	j := b.journal
	if j == nil && b.openJournal != nil {
		if opened, err := b.openJournal(); err == nil && opened != nil {
			b.journal = opened
			b.ownedJournal = true
			j = opened
		}
	}
	b.mu.Unlock()
	return ui.NewReader(ui.Options{
		Engine:   b.eng,
		Journal:  j,
		StateDir: b.sd,
	})
}

func (b *LiveBackend) LoadSnapshot(ctx context.Context) Snapshot {
	r := b.reader()
	var snap Snapshot
	var errs []string
	if fi, err := r.FactoryInfo(ctx); err != nil {
		errs = append(errs, err.Error())
	} else {
		snap.Factory = fi
	}
	if b.surf != nil {
		if st, err := b.surf.Status(ctx, b.def); err != nil {
			errs = append(errs, err.Error())
		} else {
			snap.Status = st
		}
	}
	snap.Halted = b.readHalt(ctx)
	if tasks, err := r.Tasks(ctx); err != nil {
		errs = append(errs, err.Error())
	} else {
		snap.Tasks = tasks
	}
	if runs, err := r.Runs(ctx); err == nil {
		snap.Runs = runs
	}
	if len(errs) > 0 {
		snap.Err = strings.Join(errs, "; ")
	}
	return snap
}

func (b *LiveBackend) LoadRuns(ctx context.Context) ([]ui.RunView, core.SurfaceStatus, core.HaltState, error) {
	r := b.reader()
	runs, err := r.Runs(ctx)
	var st core.SurfaceStatus
	if b.surf != nil {
		if s, serr := b.surf.Status(ctx, b.def); serr == nil {
			st = s
		}
	}
	return runs, st, b.readHalt(ctx), err
}

func (b *LiveBackend) LoadTaskDetail(ctx context.Context, tracker, id string) (ui.TaskDetail, error) {
	return b.reader().TaskDetail(ctx, tracker, id)
}

func (b *LiveBackend) NextStates(stage, env string) []ui.NextTransition {
	return ui.StageNextStates(b.cw, stage, env)
}

func (b *LiveBackend) CanReply(tracker string) bool {
	if b.eng == nil || tracker == "" {
		return false
	}
	tr, ok := b.eng.Tracker(tracker)
	if !ok {
		return false
	}
	return trackerkit.CanReply(tr)
}

func (b *LiveBackend) Reply(ctx context.Context, env, tracker, id, body string) (ReplyOutcome, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return ReplyOutcome{}, fmt.Errorf("reply message is empty")
	}
	tr, ok := b.eng.Tracker(tracker)
	if !ok {
		return ReplyOutcome{}, fmt.Errorf("tracker %q not found", tracker)
	}
	if hosted, ok := tr.(trackerkit.PersonCommenter); ok {
		c, err := hosted.CommentAsPerson(ctx, core.TaskRef{Tracker: tracker, ID: id}, body)
		if err != nil {
			return ReplyOutcome{}, fmt.Errorf("reply to %s:%s: %w", tracker, id, err)
		}
		return ReplyOutcome{Tracker: tracker, ID: id, CommentID: c.ID, Author: c.Author, Queued: true}, nil
	}
	commenter, ok := tr.(trackerkit.HumanCommenter)
	if !ok {
		return ReplyOutcome{}, fmt.Errorf("tracker %q does not support CLI replies", tracker)
	}
	ref := core.TaskRef{Tracker: tracker, ID: id}
	if env == "" {
		if resolved, _, _, err := b.eng.ResolveEnvironment(ctx, "", tracker, id); err == nil {
			env = resolved
		}
	}
	who := defaultReplyAuthor(b.def.Factory.Owner)
	c, err := commenter.AddHumanComment(ctx, ref, who, body)
	if err != nil {
		return ReplyOutcome{}, fmt.Errorf("reply to %s:%s: %w", tracker, id, err)
	}
	ev := core.Event{
		Key:         core.EffectKey(trackerkit.EventHumanComment, ref.Tracker, ref.ID, c.ID),
		Kind:        trackerkit.EventHumanComment,
		Environment: env,
		Task:        ref,
		At:          c.CreatedAt,
		Data:        map[string]any{"comment_id": c.ID, "author": c.Author},
	}
	subRes, err := b.surf.Submit(ctx, b.def, core.Delivery{Event: ev})
	if err != nil {
		return ReplyOutcome{}, fmt.Errorf("submit comment event: %w", err)
	}
	return ReplyOutcome{
		Tracker:   ref.Tracker,
		ID:        ref.ID,
		CommentID: c.ID,
		Author:    c.Author,
		Queued:    subRes.Queued,
	}, nil
}

func (b *LiveBackend) CanHalt() bool {
	_, ok := b.surf.(core.HaltSurface)
	return ok
}

func (b *LiveBackend) ToggleHalt(ctx context.Context, currentlyHalted bool) (core.HaltState, error) {
	hs, ok := b.surf.(core.HaltSurface)
	if !ok {
		return core.HaltState{}, fmt.Errorf("surface does not support halt")
	}
	if currentlyHalted {
		if err := hs.Resume(ctx, b.def); err != nil {
			return core.HaltState{}, err
		}
		return hs.ReadHalt(ctx, b.def)
	}
	return hs.Halt(ctx, b.def, core.HaltState{
		Halted: true,
		Reason: "halted from TUI",
		By:     defaultReplyAuthor(b.def.Factory.Owner),
	})
}

func (b *LiveBackend) RunLogPath(runID string) string {
	if b.sd == nil || runID == "" || strings.ContainsAny(runID, `/\`) || strings.Contains(runID, "..") {
		return ""
	}
	return filepath.Join(b.sd.LogsDir(), runID, "output.log")
}

func (b *LiveBackend) readHalt(ctx context.Context) core.HaltState {
	if hs, ok := b.surf.(core.HaltSurface); ok {
		if state, err := hs.ReadHalt(ctx, b.def); err == nil {
			return state
		}
	}
	if b.sd != nil {
		if state, err := b.sd.ReadHalt(); err == nil {
			return state
		}
	}
	return core.HaltState{}
}

func defaultReplyAuthor(owner string) string {
	for _, candidate := range []string{owner, os.Getenv("USER"), "human"} {
		if strings.TrimSpace(candidate) != "" {
			return strings.TrimSpace(candidate)
		}
	}
	return "human"
}
