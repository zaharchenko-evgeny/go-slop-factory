// Package none is a stateless core.DeliveryJournal: nothing is stored and it is not durable. It
// keeps no runs, so it is not a runtimekit.RunStore; the local surface adds in-memory runs.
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
	r.RegisterJournal(Name, func(string, core.JournalConfig) (core.DeliveryJournal, error) { return journal{}, nil })
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindJournal, Name: Name,
		Summary: "Stateless journal (air surface default)", ConfigPath: "factory.yaml: surfaces.<name>.journal", Doc: doc})
	return nil
}

//go:embed doc.md
var doc string

type journal struct{}

var _ core.DeliveryJournal = journal{}

func (journal) AcceptEvent(context.Context, core.Delivery) (bool, error) { return true, nil }
func (journal) CompleteEvent(context.Context, string) error              { return nil }
func (journal) ForgetEvent(context.Context, string) error                { return nil }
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
