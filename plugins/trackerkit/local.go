package trackerkit

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// ErrNotFound is returned by a Store when a task does not exist.
var ErrNotFound = errors.New("task not found")

// Comment is a stored task comment.
type Comment struct {
	ID        string    `yaml:"id" json:"id"`
	Author    string    `yaml:"author,omitempty" json:"author,omitempty"`
	IsBot     bool      `yaml:"is_bot,omitempty" json:"is_bot,omitempty"`
	Body      string    `yaml:"body" json:"body"`
	Slot      string    `yaml:"slot,omitempty" json:"slot,omitempty"`
	CreatedAt time.Time `yaml:"created_at" json:"created_at"`
}

// Transition is one stage change in a task's history.
type Transition struct {
	Stage string    `yaml:"stage" json:"stage"`
	At    time.Time `yaml:"at" json:"at"`
	By    string    `yaml:"by,omitempty" json:"by,omitempty"`
}

// Task is the persisted form of a local task (markdown frontmatter / sqlite row).
type Task struct {
	ID         string            `yaml:"id" json:"id"`
	Title      string            `yaml:"title" json:"title"`
	Stage      string            `yaml:"stage,omitempty" json:"stage,omitempty"`
	State      string            `yaml:"state,omitempty" json:"state,omitempty"`
	Labels     []string          `yaml:"labels,omitempty" json:"labels,omitempty"`
	Fields     map[string]string `yaml:"fields,omitempty" json:"fields,omitempty"`
	Assignee   string            `yaml:"assignee,omitempty" json:"assignee,omitempty"`
	Blockers   []string          `yaml:"blockers,omitempty" json:"blockers,omitempty"`
	Children   []string          `yaml:"children,omitempty" json:"children,omitempty"`
	Closed     bool              `yaml:"closed,omitempty" json:"closed,omitempty"`
	StageSince time.Time         `yaml:"stage_since,omitempty" json:"stage_since,omitempty"`
	UpdatedAt  time.Time         `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
	History    []Transition      `yaml:"history,omitempty" json:"history,omitempty"`
	Comments   []Comment         `yaml:"comments,omitempty" json:"comments,omitempty"`
	Lessons    []core.Lesson     `yaml:"lessons,omitempty" json:"lessons,omitempty"`
	Body       string            `yaml:"-" json:"body,omitempty"`
}

// Store persists tasks. Implementations need not be goroutine-safe: Base serializes access.
type Store interface {
	Init() error
	Load(id string) (*Task, error) // ErrNotFound when missing
	Save(t *Task) error
	All() ([]*Task, error)
	URL(id string) string
}

// Base implements core.Tracker on top of a Store.
type Base struct {
	name  string
	cfg   core.TrackerConfig
	store Store
	mu    sync.Mutex
	// Now is the clock; tests may replace it before use.
	Now func() time.Time
}

// NewBase builds a Tracker over store.
func NewBase(name string, cfg core.TrackerConfig, store Store) *Base {
	return &Base{name: name, cfg: cfg, store: store, Now: func() time.Time { return time.Now().UTC() }}
}

func (b *Base) Name() string { return b.name }

func (b *Base) EnsureStages(ctx context.Context, stages []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.store.Init()
}

// CreateTask creates a standalone root task with the first unused "T-<n>" id.
func (b *Base) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", b.name)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.store.Init(); err != nil {
		return core.TaskRef{}, err
	}
	var id string
	for n := 1; ; n++ {
		id = fmt.Sprintf("T-%d", n)
		_, err := b.store.Load(id)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return core.TaskRef{}, fmt.Errorf("tracker %s task %q: %w", b.name, id, err)
		}
	}
	now := b.Now()
	t := &Task{
		ID: id, Title: spec.Title, Body: spec.Body,
		Labels: append([]string(nil), spec.Labels...), Fields: core.CloneMap(spec.Fields),
		UpdatedAt: now,
	}
	if t.Fields == nil {
		t.Fields = map[string]string{}
	}
	if spec.Stage != "" {
		t.Stage, t.StageSince = spec.Stage, now
		t.History = []Transition{{Stage: spec.Stage, At: now, By: "factory"}}
		if st, ok := b.cfg.StateMirror[spec.Stage]; ok {
			t.State = st
		}
	}
	if err := b.store.Save(t); err != nil {
		return core.TaskRef{}, err
	}
	return core.TaskRef{Tracker: b.name, ID: t.ID}, nil
}

func (b *Base) get(id string) (*Task, error) {
	t, err := b.store.Load(id)
	if err != nil {
		return nil, fmt.Errorf("tracker %s task %q: %w", b.name, id, err)
	}
	return t, nil
}

func (b *Base) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.get(ref.ID)
	if err != nil {
		return core.TaskFacts{}, err
	}
	f := core.TaskFacts{
		ID: t.ID, Tracker: b.name, Title: t.Title, Body: t.Body, Stage: t.Stage, State: t.State,
		Labels: append([]string{}, t.Labels...), Fields: core.CloneMap(t.Fields),
		Assignee: t.Assignee, StageSince: t.StageSince, Closed: t.Closed, URL: b.store.URL(t.ID),
		BlockersClosed: true, ChildrenClosed: true,
	}
	if f.Fields == nil {
		f.Fields = map[string]string{}
	}
	for _, c := range t.Comments {
		f.Comments = append(f.Comments, core.Comment{ID: c.ID, Author: c.Author, IsBot: c.IsBot, Body: c.Body, Slot: c.Slot, CreatedAt: c.CreatedAt})
	}
	f.LastHumanCommentAfterBot = LastHumanAfterBot(f.Comments)
	for _, h := range t.History {
		f.History = append(f.History, core.StageTransition{Stage: h.Stage, At: h.At, By: h.By})
		if h.Stage == t.Stage {
			f.StageAttempts++
		}
	}
	allClosed := func(ids []string) bool {
		for _, id := range ids {
			o, err := b.store.Load(id)
			if err != nil || !o.Closed {
				return false
			}
		}
		return true
	}
	f.BlockersClosed = allClosed(t.Blockers)
	f.ChildrenClosed = allClosed(t.Children)
	return f, nil
}

func (b *Base) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.store.All()
	if err != nil {
		return nil, err
	}
	var out []core.TaskRef
	for _, t := range all {
		if !t.Closed && ScopeMatches(scope, t.Fields) {
			out = append(out, core.TaskRef{Tracker: b.name, ID: t.ID})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (b *Base) Poll(ctx context.Context, scope map[string]string, since time.Time) ([]core.Event, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.store.All()
	if err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	var out []core.Event
	for _, t := range all {
		if !ScopeMatches(scope, t.Fields) || !t.UpdatedAt.After(since) {
			continue
		}
		ref := core.TaskRef{Tracker: b.name, ID: t.ID}
		if n := len(t.History); n > 0 && t.History[n-1].At.After(since) {
			at := t.History[n-1].At
			out = append(out, core.Event{
				Key:  core.EffectKey(core.EventStageChanged, b.name, t.ID, t.Stage, fmt.Sprint(at.UnixNano())),
				Kind: core.EventStageChanged, Task: ref, At: at,
				Data: map[string]any{"stage": t.Stage},
			})
		}
		for _, c := range t.Comments {
			if c.IsBot || !c.CreatedAt.After(since) {
				continue
			}
			out = append(out, core.Event{
				Key:  core.EffectKey(core.EventHumanComment, b.name, t.ID, c.ID),
				Kind: core.EventHumanComment, Task: ref, At: c.CreatedAt,
				Data: map[string]any{"comment_id": c.ID, "author": c.Author},
			})
		}
	}
	return out, nil
}

// Apply applies one tracker effect.
func (b *Base) Apply(ctx context.Context, eff core.Effect) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.get(eff.Target.ID)
	if err != nil {
		return err
	}
	now := b.Now()
	if err := b.mutate(t, eff, now); err != nil {
		return err
	}
	t.UpdatedAt = now
	return b.store.Save(t)
}

func (b *Base) mutate(t *Task, eff core.Effect, now time.Time) error {
	switch eff.Kind {
	case core.EffectStageSet:
		stage := ArgValue(eff)
		if stage == "" {
			return fmt.Errorf("stage.set requires a value")
		}
		if stage != t.Stage {
			t.Stage = stage
			t.StageSince = now
			t.History = append(t.History, Transition{Stage: stage, At: now, By: "factory"})
		}
		if st, ok := b.cfg.StateMirror[stage]; ok {
			t.State = st
		}
		if stage == "done" || (b.cfg.DoneState != "" && t.State == b.cfg.DoneState) {
			t.Closed = true
		}
	case core.EffectLabelSet:
		l := ArgValue(eff)
		if l == "" {
			return fmt.Errorf("label.set requires a value")
		}
		t.Labels = ScopedReplace(t.Labels, l, b.cfg.ScopedPrefix)
	case core.EffectLabelUnset:
		t.Labels = Without(t.Labels, ArgValue(eff))
	case core.EffectFieldSet:
		fs, err := ResolveField(eff.Args)
		if err != nil {
			return err
		}
		if t.Fields == nil {
			t.Fields = map[string]string{}
		}
		t.Fields[fs.Name] = fs.Value
	case core.EffectCommentPut:
		t.Comments = append(t.Comments, b.botComment(t, Str(eff.Args["body"]), "", now))
	case core.EffectCommentUpsert:
		slot, body := Str(eff.Args["slot"]), Str(eff.Args["body"])
		for i := range t.Comments {
			if slot != "" && t.Comments[i].Slot == slot {
				t.Comments[i].Body = body
				return nil
			}
		}
		t.Comments = append(t.Comments, b.botComment(t, body, slot, now))
	case core.EffectAssign:
		t.Assignee = ArgValue(eff)
	case core.EffectIssueCreate:
		return b.createChildren(t, eff, now)
	case core.EffectLessonRecord:
		l, err := LessonFromArgs(eff.Args)
		if err != nil {
			return err
		}
		for _, x := range t.Lessons {
			if x == l {
				return nil
			}
		}
		t.Lessons = append(t.Lessons, l)
		t.Comments = append(t.Comments, b.botComment(t, FormatLesson(l), "", now))
		t.Labels = ScopedReplace(t.Labels, LessonLabel, nil)
	case core.EffectBlockerPark:
		return b.parkBlocker(t, eff, now)
	default:
		return fmt.Errorf("tracker %s: unsupported effect %q", b.name, eff.Kind)
	}
	return nil
}

func (b *Base) botComment(t *Task, body, slot string, now time.Time) Comment {
	return Comment{ID: fmt.Sprintf("c%d", len(t.Comments)+1), Author: "factory", IsBot: true, Body: body, Slot: slot, CreatedAt: now}
}

// newChildID picks the first unused "<parent>-<kind><n>".
func (b *Base) newChildID(parent, kind string) string {
	for n := 1; ; n++ {
		id := fmt.Sprintf("%s-%s%d", parent, kind, n)
		if _, err := b.store.Load(id); errors.Is(err, ErrNotFound) {
			return id
		}
	}
}

// findChild returns an existing linked task with title, making creation idempotent.
func (b *Base) findChild(ids []string, title string) bool {
	for _, id := range ids {
		if c, err := b.store.Load(id); err == nil && c.Title == title {
			return true
		}
	}
	return false
}

func (b *Base) createChildren(parent *Task, eff core.Effect, now time.Time) error {
	specs := ChildSpecs(eff.Args)
	if len(specs) == 0 {
		return fmt.Errorf("issue.create requires a title or children")
	}
	for _, s := range specs {
		if b.findChild(parent.Children, s.Title) {
			continue
		}
		c := &Task{
			ID: b.newChildID(parent.ID, "c"), Title: s.Title, Body: s.Body,
			Labels: append([]string(nil), s.Labels...), Fields: core.CloneMap(s.Fields),
			UpdatedAt: now,
		}
		if c.Fields == nil {
			c.Fields = map[string]string{}
		}
		// Children inherit the parent's scope fields so they stay in the same environment.
		for k, v := range parent.Fields {
			if _, ok := c.Fields[k]; !ok {
				c.Fields[k] = v
			}
		}
		if err := b.store.Save(c); err != nil {
			return err
		}
		parent.Children = append(parent.Children, c.ID)
	}
	return nil
}

func (b *Base) parkBlocker(t *Task, eff core.Effect, now time.Time) error {
	title := Str(eff.Args["title"])
	if title == "" {
		title = "Blocker for " + t.ID
	}
	if !b.findChild(t.Blockers, title) {
		body := Str(eff.Args["body"])
		if body == "" {
			body = Str(eff.Args["reason"])
		}
		n := &Task{ID: b.newChildID(t.ID, "blocker"), Title: title, Body: body, Fields: core.CloneMap(t.Fields), UpdatedAt: now}
		if err := b.store.Save(n); err != nil {
			return err
		}
		t.Blockers = append(t.Blockers, n.ID)
	}
	t.Labels = ScopedReplace(t.Labels, BlockedLabel, nil)
	return nil
}
