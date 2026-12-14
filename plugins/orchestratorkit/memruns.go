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
	mu           sync.Mutex
	runs         []runtimekit.RunRecord // in claim order
	stageEntries map[string]int
}

var (
	_ Journal                  = (*memRuns)(nil)
	_ core.StageEntryJournal   = (*memRuns)(nil)
	_ core.RunStatsProvider    = (*memRuns)(nil)
	_ runtimekit.UsageRecorder = (*memRuns)(nil)
)

func newMemRuns(j core.DeliveryJournal) *memRuns {
	return &memRuns{DeliveryJournal: j, stageEntries: map[string]int{}}
}

func (m *memRuns) StageEntries(_ context.Context, envName string, ref core.TaskRef) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stageEntries[envName+"|"+ref.String()] + 1, nil
}

func (m *memRuns) EnterStage(_ context.Context, envName string, ref core.TaskRef) error {
	if ref.ID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stageEntries[envName+"|"+ref.String()]++
	return nil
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
	m.runs = append(m.runs, rec)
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
	if u.SessionID != "" {
		r.SessionID = u.SessionID
	}
	if u.Branch != "" {
		r.Branch = u.Branch
	}
	return nil
}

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

func (m *memRuns) RecordRunUsage(_ context.Context, id core.RunID, usage core.RunUsage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return core.ErrNotFound
	}
	m.runs[i].Usage = usage
	return nil
}

func (m *memRuns) Name() string { return "memory" }

// TaskUsage counts like the sqlite journal: cancelled runs are skipped, and lost runs keep their
// usage but count as neither agent runs nor fix rounds. A restart forgets the counts.
func (m *memRuns) TaskUsage(_ context.Context, env string, task core.TaskRef, fixNodes []string) (core.TaskUsage, error) {
	var out core.TaskUsage
	for _, r := range m.list(func(r runtimekit.RunRecord) bool {
		return r.Tracker == task.Tracker && r.TaskID == task.ID && r.State != core.RunStateCancelled &&
			(env == "" || r.Environment == env || r.Environment == "")
	}) {
		if r.State != core.RunStateLost {
			out.AgentRuns++
			if slices.Contains(fixNodes, r.Node) {
				out.FixRounds++
			}
		}
		out.TokensIn += r.Usage.InputTokens
		out.TokensOut += r.Usage.OutputTokens
		out.CostUSD += r.Usage.CostUSD
	}
	return out, nil
}

func (m *memRuns) GetRun(_ context.Context, id core.RunID) (runtimekit.RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(id)
	if i < 0 {
		return runtimekit.RunRecord{}, core.ErrNotFound
	}
	return m.runs[i], nil
}

// list returns the stored runs that keep, oldest first.
func (m *memRuns) list(keep func(runtimekit.RunRecord) bool) []runtimekit.RunRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []runtimekit.RunRecord
	for _, r := range m.runs {
		if keep(r) {
			out = append(out, r)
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
