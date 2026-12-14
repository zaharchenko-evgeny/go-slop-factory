package orchestratorkit

import (
	"context"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
)

// openMemRuns returns one memRuns per path, so the suites' reopen sees what the process stored.
func openMemRuns(t *testing.T) kittest.OpenRuns {
	reg := core.NewRegistry()
	if err := reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	stores := map[string]*memRuns{}
	return func(t *testing.T, path string) kittest.RunStoreCloser {
		mu.Lock()
		defer mu.Unlock()
		if m, ok := stores[path]; ok {
			return m
		}
		j, err := reg.NewJournal(none.Name, core.JournalConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		stores[path] = newMemRuns(j)
		return stores[path]
	}
}

func TestMemRunsPassesRunStoreSuite(t *testing.T) {
	kittest.RunStoreSuite(t, openMemRuns(t))
}

func TestMemRunsStageEntries(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	j, err := reg.NewJournal(none.Name, core.JournalConfig{})
	if err != nil {
		t.Fatal(err)
	}
	m := newMemRuns(j)
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "tasks", ID: "T-1"}
	other := core.TaskRef{Tracker: "tasks", ID: "T-2"}
	if got, err := m.StageEntries(ctx, "main", ref); err != nil || got != 1 {
		t.Fatalf("initial StageEntries = %d, %v; want 1", got, err)
	}
	if err := m.EnterStage(ctx, "main", ref); err != nil {
		t.Fatal(err)
	}
	if got, err := m.StageEntries(ctx, "main", ref); err != nil || got != 2 {
		t.Fatalf("after EnterStage = %d, %v; want 2", got, err)
	}
	if got, err := m.StageEntries(ctx, "main", other); err != nil || got != 1 {
		t.Fatalf("other task StageEntries = %d, %v; want 1", got, err)
	}
}
