// Package cron emits schedule.tick events for workflow nodes that declare a schedule.
package cron

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

//go:embed doc.md
var docMD string

// logf reports skipped schedules; tests replace it.
var logf = log.Printf

// Plugin registers the "cron" event source.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "trigger-cron" }

func (plugin) Register(r *core.Registry) error {
	core.RegisterEventSource(r, "cron", func(def core.Definition, cfg map[string]any) (core.EventSource, error) {
		src, err := NewSource(def)
		if err != nil {
			return nil, err
		}
		for _, e := range src.Skipped {
			logf("cron: %v", e)
		}
		return src, nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEventSource, Name: "cron", ConfigPath: "workflow.yaml: nodes.<name>.schedule",
		Summary: "Emits schedule.tick for nodes with a cron or interval schedule.",
		Doc:     docMD,
	})
	return nil
}

type entry struct {
	node, env string
	sched     *triggerkit.Schedule
}

// Source emits one schedule.tick per scheduled node and environment at each fire time.
type Source struct {
	entries []entry
	// Skipped lists nodes whose schedule failed to parse; the other nodes still fire.
	Skipped []error
	// Now and Wait are the clock; tests replace them. Wait blocks until the wall time until or ctx ends.
	Now  func() time.Time
	Wait func(ctx context.Context, until time.Time) error
}

// NewSource parses the schedule of every non-human node in def, skipping (and recording) bad ones.
func NewSource(def core.Definition) (*Source, error) {
	src := &Source{Now: time.Now, Wait: wait}
	rk := runtimekit.Config(def)
	for name, node := range def.Workflow.Nodes {
		keys, err := triggerkit.OfNode(node)
		if err != nil {
			src.Skipped = append(src.Skipped, fmt.Errorf("node %q skipped: %w", name, err))
			continue
		}
		if keys.Schedule == "" || rk.IsHuman(node.Agent) {
			continue
		}
		sched, err := triggerkit.ParseSchedule(keys.Schedule, keys.Timezone)
		if err != nil {
			src.Skipped = append(src.Skipped, fmt.Errorf("node %q skipped: %w", name, err))
			continue
		}
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if len(envs) == 0 {
			envs = []string{""}
		}
		for _, env := range envs {
			src.entries = append(src.entries, entry{node: name, env: env, sched: sched})
		}
	}
	sort.Slice(src.Skipped, func(i, j int) bool { return src.Skipped[i].Error() < src.Skipped[j].Error() })
	sort.Slice(src.entries, func(i, j int) bool {
		a, b := src.entries[i], src.entries[j]
		return a.node < b.node || a.node == b.node && a.env < b.env
	})
	return src, nil
}

func (src *Source) Name() string { return "cron" }

// retryDelay paces a tick whose emit failed, so a busy journal is not hammered.
const retryDelay = time.Second

// Run emits ticks until ctx ends. Ticks missed while emit was slow are delivered on catch-up. A tick
// whose emit fails is not advanced past: it is emitted again after retryDelay.
func (src *Source) Run(ctx context.Context, emit func(core.Event) error) error {
	cursor := src.Now()
	for {
		var fire time.Time
		for _, e := range src.entries {
			if n := e.sched.Next(cursor); !n.IsZero() && (fire.IsZero() || n.Before(fire)) {
				fire = n
			}
		}
		if fire.IsZero() {
			<-ctx.Done()
			return nil
		}
		if err := src.Wait(ctx, fire); err != nil || ctx.Err() != nil {
			return nil
		}
		failed := false
		for _, e := range src.entries {
			if e.sched.Next(cursor).Equal(fire) {
				if err := emit(core.Event{
					Key:         core.EffectKey("cron", e.env, e.node, fire.UTC().Format(time.RFC3339)),
					Kind:        core.EventScheduleTick,
					Environment: e.env,
					Data:        map[string]any{"node": e.node, "schedule": e.sched.Expr},
					At:          fire,
				}); err != nil {
					log.Printf("cron %s %s at %s: %v; retrying", e.node, e.env, fire.UTC().Format(time.RFC3339), err)
					failed = true
				}
			}
		}
		if failed {
			if err := src.Wait(ctx, src.Now().Add(retryDelay)); err != nil || ctx.Err() != nil {
				return nil
			}
			continue // cursor stays put, so the same fire time is emitted again; duplicates are deduped by key
		}
		cursor = fire
	}
}

func wait(ctx context.Context, until time.Time) error {
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
