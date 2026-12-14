package local_test

import (
	"errors"
	"os"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// journal: none drives a task in one pass with no durable row: the agent's synchronous outcome moves
// the stage, the tracker keeps it, and no journal file is written (the guarantee does not hold).
func TestJournalNoneDrivesWithoutDurableRows(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "none"
	f.def.Factory.Surfaces["local"] = cfg
	f.sync() // the agent's in-run `factory outcome` reads this definition
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "the dev run did not move the task", func() bool { return f.task().Stage == "in-review" })
	stop()

	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sd.File(statekit.DefaultJournalFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal none wrote %s: %v", statekit.DefaultJournalFile, err)
	}
	if stage := f.task().Stage; stage != "in-review" {
		t.Fatalf("stage = %q, want the tracker's in-review", stage)
	}
}
