package trackerkit

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	// Trusted means the factory, or someone who may change the task itself, wrote the comment. IsBot
	// does not say that: on a shared tracker anyone can post a factory marker.
	Trusted bool `yaml:"trusted,omitempty" json:"trusted,omitempty"`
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
	Lessons    []Lesson          `yaml:"lessons,omitempty" json:"lessons,omitempty"`
	Key        string            `yaml:"key,omitempty" json:"key,omitempty"`
	Body       string            `yaml:"-" json:"body,omitempty"`
}

// entered returns when the task entered its stage, zero when a person wrote the stage into the task and
// nothing has recorded that yet.
func (t *Task) entered() time.Time {
	if n := len(t.History); n > 0 && t.History[n-1].Stage != t.Stage {
		return time.Time{}
	}
	return t.StageSince
}

// Store persists tasks. Implementations need not be goroutine-safe: Base serializes access.
type Store interface {
	Init(ctx context.Context) error
	// Lock keeps other processes from changing tasks until unlock: agents apply outcomes in their own process.
	Lock(ctx context.Context) (unlock func(), err error)
	Load(ctx context.Context, id string) (*Task, error) // ErrNotFound when missing
	Save(ctx context.Context, t *Task) error
	All(ctx context.Context) ([]*Task, error)
	URL(id string) string
}

// Base implements core.Tracker on top of a Store.
type Base struct {
	name  string
	cfg   Config
	store Store
	mu    sync.Mutex
	// Now is the clock; tests may replace it before use.
	Now func() time.Time
}

// NewBase builds a Tracker over store.
func NewBase(name string, cfg Config, store Store) *Base {
	return &Base{name: name, cfg: cfg, store: store, Now: func() time.Time { return time.Now().UTC() }}
}

func (b *Base) Name() string { return b.name }

// Close closes the store when it implements io.Closer.
func (b *Base) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.store.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

func (b *Base) EnsureStages(ctx context.Context, stages []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.store.Init(ctx)
}

// CreateTask creates a standalone root task with the first unused "T-<n>" id.
func (b *Base) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", b.name)
	}
	unlock, err := b.lock(ctx)
	if err != nil {
		return core.TaskRef{}, err
	}
	defer unlock()
	if ref, found, err := b.findKey(ctx, spec.Key); err != nil || found {
		return ref, err
	}
	var id string
	for n := 1; ; n++ {
		id = fmt.Sprintf("T-%d", n)
		_, err := b.store.Load(ctx, id)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return core.TaskRef{}, fmt.Errorf("tracker %s task %q: %w", b.name, id, err)
		}
	}
	now := b.Now()
	t := &Task{
		ID: id, Title: spec.Title, Body: spec.Body, Key: spec.Key,
		Labels:    append([]string(nil), spec.Labels...),
		Fields:    core.CloneMap(spec.Fields),
		Blockers:  append([]string(nil), spec.BlockedBy...),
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
	if err := b.store.Save(ctx, t); err != nil {
		return core.TaskRef{}, err
	}
	return core.TaskRef{Tracker: b.name, ID: t.ID}, nil
}

func (b *Base) get(ctx context.Context, id string) (*Task, error) {
	t, err := b.store.Load(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("tracker %s task %q: %w", b.name, id, err)
	}
	return t, nil
}

func (b *Base) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.get(ctx, ref.ID)
	if err != nil {
		return core.TaskFacts{}, err
	}
	f := core.TaskFacts{
		ID: t.ID, Tracker: b.name, Title: t.Title, Stage: t.Stage,
		Fields: core.CloneMap(t.Fields), StageSince: t.entered(), Closed: t.Closed, URL: b.store.URL(t.ID),
	}
	if f.Fields == nil {
		f.Fields = map[string]string{}
	}
	comments := append([]Comment(nil), t.Comments...)
	history := make([]StageTransition, 0, len(t.History))
	for _, h := range t.History {
		history = append(history, StageTransition{Stage: h.Stage, At: h.At, By: h.By})
		if h.Stage == t.Stage {
			f.StageAttempts++
		}
	}
	allClosed := func(ids []string) bool {
		for _, id := range ids {
			o, err := b.store.Load(ctx, id)
			if err != nil || !o.Closed {
				return false
			}
		}
		return true
	}
	SetTaskData(&f, TaskInfo{
		Body:                     t.Body,
		State:                    t.State,
		Labels:                   append([]string{}, t.Labels...),
		Assignee:                 t.Assignee,
		Blockers:                 append([]string{}, t.Blockers...),
		Children:                 append([]string{}, t.Children...),
		BlockersClosed:           allClosed(t.Blockers),
		ChildrenClosed:           allClosed(t.Children),
		Comments:                 comments,
		LastHumanCommentAfterBot: LastHumanAfterBot(comments),
		History:                  history,
	})
	return f, nil
}

func (b *Base) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	all, err := b.store.All(ctx)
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
	all, err := b.store.All(ctx)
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
				Key:  core.EffectKey(EventHumanComment, b.name, t.ID, c.ID),
				Kind: EventHumanComment, Task: ref, At: c.CreatedAt,
				Data: map[string]any{"comment_id": c.ID, "author": c.Author},
			})
		}
	}
	return out, nil
}

// Apply applies one tracker effect.
func (b *Base) Apply(ctx context.Context, eff core.Effect) error {
	unlock, err := b.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	t, err := b.get(ctx, eff.Target.ID)
	if err != nil {
		return err
	}
	now := b.Now()
	if leaves := eff.Kind == core.EffectStageSet && ArgValue(eff) != t.Stage; t.Stage != "" && t.entered().IsZero() && !leaves {
		t.StageSince = now
		t.History = append(t.History, Transition{Stage: t.Stage, At: now, By: "human"})
	}
	if err := b.mutate(ctx, t, eff, now); err != nil {
		return err
	}
	t.UpdatedAt = now
	return b.store.Save(ctx, t)
}

func (b *Base) mutate(ctx context.Context, t *Task, eff core.Effect, now time.Time) error {
	if err := ValidateCommentBody(eff); err != nil {
		return err
	}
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
	case EffectLabelSet:
		l := ArgValue(eff)
		if l == "" {
			return fmt.Errorf("label.set requires a value")
		}
		t.Labels = ScopedReplace(t.Labels, l, b.cfg.ScopedPrefix)
	case EffectLabelUnset:
		t.Labels = Without(t.Labels, ArgValue(eff))
	case EffectFieldSet:
		fs, err := ResolveField(eff.Args)
		if err != nil {
			return err
		}
		if t.Fields == nil {
			t.Fields = map[string]string{}
		}
		t.Fields[fs.Name] = fs.Value
	case EffectCommentPut:
		t.Comments = append(t.Comments, b.botComment(t, CommentBody(eff), "", now))
	case EffectCommentUpsert:
		slot, body := Str(eff.Args["slot"]), CommentBody(eff)
		for i := range t.Comments {
			if slot != "" && t.Comments[i].Slot == slot {
				t.Comments[i].Body = body
				return nil
			}
		}
		t.Comments = append(t.Comments, b.botComment(t, body, slot, now))
	case EffectAssign:
		t.Assignee = ArgValue(eff)
	case EffectIssueCreate:
		return b.createChildren(ctx, t, eff, now)
	case EffectLessonRecord:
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
	case EffectBlockerPark:
		return b.parkBlocker(ctx, t, eff, now)
	default:
		return fmt.Errorf("tracker %s: unsupported effect %q", b.name, eff.Kind)
	}
	return nil
}

func (b *Base) botComment(t *Task, body, slot string, now time.Time) Comment {
	return Comment{ID: fmt.Sprintf("c%d", len(t.Comments)+1), Author: "factory", IsBot: true, Trusted: true, Body: body, Slot: slot, CreatedAt: now}
}

// newChildID picks the first unused "<parent>-<kind><n>".
func (b *Base) newChildID(ctx context.Context, parent, kind string) (string, error) {
	for n := 1; ; n++ {
		id := fmt.Sprintf("%s-%s%d", parent, kind, n)
		_, err := b.store.Load(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return id, nil
		}
		if err != nil {
			return "", fmt.Errorf("tracker %s task %q: %w", b.name, id, err)
		}
	}
}

// findChild returns an existing linked task with title, making creation idempotent.
func (b *Base) findChild(ctx context.Context, ids []string, title string) bool {
	for _, id := range ids {
		if c, err := b.store.Load(ctx, id); err == nil && c.Title == title {
			return true
		}
	}
	return false
}

func (b *Base) createChildren(ctx context.Context, parent *Task, eff core.Effect, now time.Time) error {
	specs := ChildSpecs(eff.Args)
	if len(specs) == 0 {
		return fmt.Errorf("issue.create requires a title or children")
	}
	for _, s := range specs {
		if b.findChild(ctx, parent.Children, s.Title) {
			continue
		}
		id, err := b.newChildID(ctx, parent.ID, "c")
		if err != nil {
			return err
		}
		c := &Task{
			ID: id, Title: s.Title, Body: s.Body,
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
		if err := b.store.Save(ctx, c); err != nil {
			return err
		}
		parent.Children = append(parent.Children, c.ID)
	}
	return nil
}

func (b *Base) parkBlocker(ctx context.Context, t *Task, eff core.Effect, now time.Time) error {
	title := Str(eff.Args["title"])
	if title == "" {
		title = "Blocker for " + t.ID
	}
	if !b.findChild(ctx, t.Blockers, title) {
		body := Str(eff.Args["body"])
		if body == "" {
			body = Str(eff.Args["reason"])
		}
		id, err := b.newChildID(ctx, t.ID, "blocker")
		if err != nil {
			return err
		}
		n := &Task{ID: id, Title: title, Body: body, Fields: core.CloneMap(t.Fields), UpdatedAt: now}
		if err := b.store.Save(ctx, n); err != nil {
			return err
		}
		t.Blockers = append(t.Blockers, n.ID)
	}
	t.Labels = ScopedReplace(t.Labels, BlockedLabel, nil)
	return nil
}
