package local_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
)

// journal: none drives a task in one pass with no durable row: the agent's synchronous outcome moves
// the stage, the tracker keeps it, and the SQLite journal stays empty (the guarantee does not hold).
func TestJournalNoneDrivesWithoutDurableRows(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "none"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "the dev run did not move the task", func() bool { return f.task().Stage == "in-review" })
	stop()

	if runs := f.runs(); len(runs) != 0 {
		t.Fatalf("journal none kept %d durable runs: %+v", len(runs), runs)
	}
	if stage := f.task().Stage; stage != "in-review" {
		t.Fatalf("stage after a restart-truncated journal = %q, want the tracker's in-review", stage)
	}
}
