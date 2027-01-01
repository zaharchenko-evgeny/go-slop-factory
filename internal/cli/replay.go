package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
)

func (a *App) cmdReplay(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	dbPath := fs.String("db", "", "path to decisions SQLite store")
	sinceDur := fs.Duration("since", 0, "replay decisions within this lookback duration (e.g. 168h)")
	limit := fs.Int("limit", 0, "maximum number of decisions to replay (0 = all)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	openStore, ok := core.LookupSlot[observerkit.DecisionStoreOpener](a.Reg, observerkit.DecisionStoreSlot, "decisions")
	if !ok {
		return errors.New("decisions observer store is not registered")
	}
	store, err := openStore(ctx, def, *dbPath)
	if err != nil {
		return err
	}
	defer store.Close(ctx)
	var since time.Time
	if *sinceDur > 0 {
		since = time.Now().UTC().Add(-*sinceDur)
	}
	records, err := store.List(ctx, since, *limit)
	if err != nil {
		return err
	}
	diffs := observerkit.ReplayDecisions(cw, records)
	if jsonOut {
		return writeJSON(a.Stdout, map[string]any{
			"replayed": len(records),
			"changed":  len(diffs),
			"diffs":    diffs,
		})
	}
	fmt.Fprintf(a.Stdout, "replayed=%d changed=%d\n", len(records), len(diffs))
	for _, d := range diffs {
		fmt.Fprintf(a.Stdout, "  #%d task=%s event=%s old=%v new=%v\n", d.Seq, d.Task, d.EventKind, d.OldEffects, d.NewEffects)
	}
	return nil
}
