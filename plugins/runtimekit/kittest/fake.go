package kittest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Comment is one comment the fake tracker keeps: slot is set by comment.put and comment.upsert.
type Comment struct {
	Slot string
	Body string
}

// FakeTracker is an in-memory core.Tracker: no files, no network, so a run never touches a real
// tracker and the test reads the applied effects back directly.
type FakeTracker struct {
	name string

	mu       sync.Mutex
	id       string
	title    string
	stage    string
	labels   []string
	comments []Comment
}

var _ core.Tracker = (*FakeTracker)(nil)

var errNoSuchTask = errors.New("fake tracker: no such task")

// NewFakeTracker returns a tracker holding one open task in stage.
func NewFakeTracker(name, id, title, stage string) *FakeTracker {
	return &FakeTracker{name: name, id: id, title: title, stage: stage}
}

func (f *FakeTracker) Name() string { return f.name }

func (f *FakeTracker) ReadTask(_ context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref.ID != f.id {
		return core.TaskFacts{}, errNoSuchTask
	}
	return core.TaskFacts{
		ID: f.id, Tracker: f.name, Title: f.title, Stage: f.stage,
		Data: map[string]any{"labels": slices.Clone(f.labels)},
	}, nil
}

func (f *FakeTracker) ListActive(_ context.Context, _ map[string]string) ([]core.TaskRef, error) {
	return []core.TaskRef{{Tracker: f.name, ID: f.id}}, nil
}

func (f *FakeTracker) EnsureStages(context.Context, []string) error { return nil }

func (f *FakeTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}

// Apply records the tracker effects the engine decides, so a test can assert the stage moves and
// the comment slots a run produced.
func (f *FakeTracker) Apply(_ context.Context, eff core.Effect) error {
	id, err := trackerkit.ApplyTarget(eff)
	if err != nil {
		return err
	}
	if id != f.id {
		return errNoSuchTask
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch eff.Kind {
	case core.EffectStageSet:
		f.stage = trackerkit.ArgValue(eff)
	case trackerkit.EffectCommentPut:
		f.comments = append(f.comments, Comment{Slot: trackerkit.Str(eff.Args["slot"]), Body: trackerkit.CommentBody(eff)})
	case trackerkit.EffectCommentUpsert:
		slot, body := trackerkit.Str(eff.Args["slot"]), trackerkit.CommentBody(eff)
		for i := range f.comments {
			if f.comments[i].Slot == slot {
				f.comments[i].Body = body
				return nil
			}
		}
		f.comments = append(f.comments, Comment{Slot: slot, Body: body})
	case trackerkit.EffectLabelSet:
		if l := trackerkit.ArgValue(eff); !slices.Contains(f.labels, l) {
			f.labels = append(f.labels, l)
		}
	case trackerkit.EffectLabelUnset:
		f.labels = slices.DeleteFunc(f.labels, func(l string) bool { return l == trackerkit.ArgValue(eff) })
	default:
		return fmt.Errorf("fake tracker: unsupported effect %q", eff.Kind)
	}
	return nil
}

// State reports the task's current stage, labels and comments.
func (f *FakeTracker) State() (stage string, labels []string, comments []Comment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stage, slices.Clone(f.labels), slices.Clone(f.comments)
}

// Comment returns the body of the first comment in slot, and whether it exists.
func (f *FakeTracker) Comment(slot string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.comments {
		if c.Slot == slot {
			return c.Body, true
		}
	}
	return "", false
}

// AddLabel puts label on the task the way a person or an intake rule would.
func (f *FakeTracker) AddLabel(label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.labels, label) {
		f.labels = append(f.labels, label)
	}
}

// SetStage puts the task in stage the way a person moving the ticket would.
func (f *FakeTracker) SetStage(stage string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stage = stage
}

// Question is one message the fake notifications channel received.
type Question struct {
	Title string
	Body  string
}

// FakeChannel is a notifications.Channel that keeps the messages instead of sending them.
type FakeChannel struct {
	mu   sync.Mutex
	sent []Question
}

var _ notifications.Channel = (*FakeChannel)(nil)

// Ref returns the ref of the fixture task.
func (f *FakeTracker) Ref() core.TaskRef { return core.TaskRef{Tracker: f.name, ID: f.id} }

// Name is the channel name a definition references in its ask channels list.
func (f *FakeChannel) Name() string { return "questions" }

func (f *FakeChannel) Send(_ context.Context, m notifications.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, Question{Title: m.Title, Body: m.Text})
	return nil
}

// Sent returns the messages the channel received.
func (f *FakeChannel) Sent() []Question {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}
