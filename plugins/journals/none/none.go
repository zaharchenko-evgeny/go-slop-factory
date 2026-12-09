// Package none is a stateless core.Journal: nothing is stored, every claim succeeds, and it is not
// durable, so it cannot back the local surface.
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
func (journal) UpdateRun(context.Context, core.RunID, core.RunUpdate) error {
	return nil
}
func (journal) FinishRun(context.Context, core.RunID, core.RunState, string, string) error {
	return nil
}
func (journal) ClaimRunCompletion(context.Context, core.RunID, core.RunCompletion) (bool, error) {
	return true, nil
}
func (journal) UpdateRunCompletion(context.Context, core.RunID, core.RunCompletion) error {
	return nil
}
func (journal) ClearRunCompletion(context.Context, core.RunID) error {
	return nil
}
func (journal) ListPendingCompletions(context.Context) ([]core.RunRecord, error) {
	return []core.RunRecord{}, nil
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
func (journal) CountRuns(context.Context, core.TaskRef) (core.RunCounts, error) {
	return core.RunCounts{ByNode: map[string]int{}}, nil
}
func (journal) AcceptEvent(context.Context, core.Delivery) (bool, error) { return true, nil }
func (journal) CompleteEvent(context.Context, string) error              { return nil }
func (journal) FailEvent(context.Context, string, string, int) (bool, error) {
	return false, nil
}
func (journal) PendingEvents(context.Context) ([]core.Delivery, error) {
	return []core.Delivery{}, nil
}
func (journal) EffectApplied(context.Context, string, string) (bool, error) { return false, nil }
func (journal) MarkEffectApplied(context.Context, string, string) error     { return nil }
func (journal) Decision(context.Context, string, string) ([]core.Effect, bool, error) {
	return nil, false, nil
}
func (journal) StoreDecision(context.Context, string, string, []core.Effect) error { return nil }
func (journal) Durable() bool                                                      { return false }
func (journal) Close() error                                                       { return nil }
