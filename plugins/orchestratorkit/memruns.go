package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// memRuns adds an in-memory run store to a journal that keeps no runs, such as "none": one
// process tracks its own runs, and a restart forgets them.
type memRuns struct {
	core.DeliveryJournal
	mu   sync.Mutex
	runs []runtimekit.RunRecord // in claim order
}

var _ Journal = (*memRuns)(nil)

func newMemRuns(j core.DeliveryJournal) *memRuns { return &memRuns{DeliveryJournal: j} }

// copyRun detaches the pointer fields of r from the stored record.
func copyRun(r runtimekit.RunRecord) runtimekit.RunRecord {
	if r.Recovery != nil {
		rec := *r.Recovery
		r.Recovery = &rec
	}
	if r.Completion != nil {
		c := *r.Completion
		r.Completion = &c
	}
	return r
}

func (m *memRuns) find(id core.RunID) int {
	return slices.IndexFunc(m.runs, func(r runtimekit.RunRecord) bool { return r.RunID == id })
}

func (m *memRuns) ClaimRun(_ context.Context, rec runtimekit.RunRecord) (bool, error) {
	if rec.RunID == "" {
		return false, errors.New("run id must not be empty")
	}
	if rec.State == "" {
		rec.State = core.RunStatePending
	}
	if !rec.Active() {
		return false, fmt.Errorf("cannot claim run in state %q", rec.State)
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = time.Now()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		sameNode := rec.TaskID != "" && r.Active() && r.Tracker == rec.Tracker && r.TaskID == rec.TaskID && r.Node == rec.Node
		sameKey := rec.StartKey != "" && r.StartKey == rec.StartKey && r.State != core.RunStateCancelled && r.State != core.RunStateLost
		if r.RunID == rec.RunID || sameNode || sameKey {
			return false, nil
		}
	}
	m.runs = append(m.runs, copyRun(rec))
	return true, nil
}

func (m *memRuns) UpdateRun(_ context.Context, id core.RunID, u runtimekit.RunUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 || !m.runs[i].Active() {
		return core.ErrNotFound
	}
	r := &m.runs[i]
	if u.State != "" {
		r.State = u.State
	}
	if u.ExternalID != "" {
		r.ExternalID = u.ExternalID
	}
	if u.Recovery != nil {
		rec := *u.Recovery
		r.Recovery = &rec
	}
	return nil
}

// FinishRun keeps the completion, like the sqlite journal, until ClearRunCompletion drops it.
func (m *memRuns) FinishRun(_ context.Context, id core.RunID, st core.RunState, outcome, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return core.ErrNotFound
	}
	r := &m.runs[i]
	r.State, r.Outcome, r.Note, r.FinishedAt = st, outcome, note, time.Now()
	return nil
}

func (m *memRuns) GetRun(_ context.Context, id core.RunID) (runtimekit.RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return runtimekit.RunRecord{}, core.ErrNotFound
	}
	return copyRun(m.runs[i]), nil
}

// list returns the stored runs that keep, oldest first.
func (m *memRuns) list(keep func(runtimekit.RunRecord) bool) []runtimekit.RunRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []runtimekit.RunRecord
	for _, r := range m.runs {
		if keep(r) {
			out = append(out, copyRun(r))
		}
	}
	slices.SortStableFunc(out, func(a, b runtimekit.RunRecord) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (m *memRuns) ListRuns(_ context.Context, limit int) ([]runtimekit.RunRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	out := m.list(func(runtimekit.RunRecord) bool { return true })
	slices.Reverse(out)
	return out[:min(limit, len(out))], nil
}

func (m *memRuns) ListActiveRuns(context.Context) ([]runtimekit.RunRecord, error) {
	return m.list(runtimekit.RunRecord.Active), nil
}

func (m *memRuns) CountRuns(_ context.Context, task core.TaskRef) (runtimekit.RunCounts, error) {
	c := runtimekit.RunCounts{ByNode: map[string]int{}}
	for _, r := range m.list(func(r runtimekit.RunRecord) bool {
		return r.Tracker == task.Tracker && r.TaskID == task.ID && r.State != core.RunStateCancelled
	}) {
		c.ByNode[r.Node]++
		c.Total++
	}
	return c, nil
}

func (m *memRuns) ClaimRunCompletion(_ context.Context, id core.RunID, c runtimekit.RunCompletion) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return false, core.ErrNotFound
	}
	if !m.runs[i].Active() || m.runs[i].Completion != nil {
		return false, nil
	}
	m.runs[i].Completion = &c
	return true, nil
}

func (m *memRuns) UpdateRunCompletion(_ context.Context, id core.RunID, c runtimekit.RunCompletion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 || m.runs[i].Completion == nil {
		return core.ErrNotFound
	}
	m.runs[i].Completion = &c
	return nil
}

func (m *memRuns) ClearRunCompletion(_ context.Context, id core.RunID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return core.ErrNotFound
	}
	m.runs[i].Completion = nil
	return nil
}

func (m *memRuns) ListPendingCompletions(context.Context) ([]runtimekit.RunRecord, error) {
	return m.list(func(r runtimekit.RunRecord) bool { return r.Completion != nil }), nil
}
