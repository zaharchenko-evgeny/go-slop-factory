// Package none is a stateless core.Journal: nothing is stored, every claim succeeds.
package none

import (
	"context"
	_ "embed"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Name is the journal's registry name.
const Name = "none"

type plugin struct{}

// Plugin returns the "none" journal plugin.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "journal-none" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterJournal(Name, func(string, core.JournalConfig) (core.Journal, error) { return journal{}, nil })
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindJournal, Name: Name,
		Summary: "Stateless journal (air surface default)", ConfigPath: "factory.yaml: surfaces.<name>.journal", Doc: doc})
	return nil
}

//go:embed doc.md
var doc string

type journal struct{}

var _ core.Journal = journal{}

func (journal) ClaimRun(context.Context, core.RunRecord) (bool, error) { return true, nil }
func (journal) UpdateRunState(context.Context, core.RunID, core.RunState, string) error {
	return nil
}
func (journal) FinishRun(context.Context, core.RunID, core.RunState, string, string) error {
	return nil
}
func (journal) GetRun(context.Context, core.RunID) (core.RunRecord, error) {
	return core.RunRecord{}, core.ErrNotFound
}
func (journal) ListRuns(context.Context, int) ([]core.RunRecord, error) {
	return []core.RunRecord{}, nil
}
func (journal) ListActiveRuns(context.Context) ([]core.RunRecord, error) {
	return []core.RunRecord{}, nil
}
func (journal) AcceptEvent(context.Context, core.Event) (bool, error) { return true, nil }
func (journal) RecordPending(context.Context, []core.Effect) error    { return nil }
func (journal) MarkApplied(context.Context, string) error             { return nil }
func (journal) PendingEffects(context.Context) ([]core.Effect, error) {
	return []core.Effect{}, nil
}
func (journal) Close() error { return nil }
