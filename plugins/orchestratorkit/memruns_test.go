package orchestratorkit

import (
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

func TestMemRunsPassesRunCompletionSuite(t *testing.T) {
	kittest.RunCompletionSuite(t, openMemRuns(t))
}
