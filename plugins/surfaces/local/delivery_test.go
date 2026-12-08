package local_test

import (
	"context"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
)

func TestJournalThatStoresNothingIsRefused(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = none.Name
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := `journal "none" stores nothing across restarts`
	errs := []error{surf.Apply(ctx, f.def, core.Plan{})}
	_, err = surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{})
	errs = append(errs, err)
	_, err = surf.Submit(ctx, f.def, core.Delivery{Event: core.Event{Key: "k", Kind: core.EventManual, Task: f.ref()}})
	errs = append(errs, err)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `use journal "sqlite"`) {
			t.Fatalf("call %d: err = %v", i, err)
		}
	}
}
