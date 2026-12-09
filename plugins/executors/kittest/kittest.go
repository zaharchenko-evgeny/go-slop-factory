// Package kittest is a conformance suite every runtimekit.Executor must pass.
package kittest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Harness supplies an initialized runtimekit.Executor plus command/workspace builders for kittest.
type Harness struct {
	Executor runtimekit.Executor
	Spec     func(id core.RunID) runtimekit.WorkspaceSpec
	// RunCmd builds a command expected to finish with ExitCode 0 and RunStateSucceeded.
	RunCmd func(ws runtimekit.Workspace) runtimekit.AgentCmd
	// LongCmd builds a command that stays active until cancelled or ReleaseLong is invoked.
	LongCmd func(ws runtimekit.Workspace) runtimekit.AgentCmd
	// ReleaseLong unblocks active runs once Collect/Stop verification is ready (optional for mock runners).
	ReleaseLong func(id core.RunID)
}

// Run executes the runtimekit.Executor conformance suite.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	ctx := context.Background()

	t.Run("name, caps, prepare, list and unprepared start", func(t *testing.T) {
		h := newHarness(t)
		if h.Executor.Name() == "" {
			t.Fatal("Executor.Name() is empty")
		}
		if c := h.Executor.Caps(); c.Isolation == "" {
			t.Fatalf("Caps().Isolation is empty: %+v", c)
		}
		if _, err := h.Executor.Start(ctx, runtimekit.Workspace{RunID: "unprepared"}, runtimekit.AgentCmd{Binary: "true"}); err == nil {
			t.Fatal("Start on unprepared workspace must fail")
		}
		ws, err := h.Executor.Prepare(ctx, h.Spec("kt-1"))
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		defer func() { _ = h.Executor.Teardown(context.Background(), ws.RunID) }()
		ids, err := h.Executor.List(ctx)
		if err != nil || !slices.Contains(ids, "kt-1") {
			t.Fatalf("List = %v, %v; want kt-1", ids, err)
		}
	})

	t.Run("start, duplicate rejection, collect and teardown lifecycle", func(t *testing.T) {
		h := newHarness(t)
		ws, err := h.Executor.Prepare(ctx, h.Spec("kt-2"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Executor.Teardown(context.Background(), ws.RunID) }()

		longCmd := h.LongCmd(ws)
		handle, err := h.Executor.Start(ctx, ws, longCmd)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if handle.RunID != ws.RunID || handle.ExternalID == "" {
			t.Fatalf("unexpected RunHandle: %+v", handle)
		}
		if _, err := h.Executor.Start(ctx, ws, longCmd); err == nil {
			t.Fatal("duplicate Start on running RunID must fail")
		}
		if h.ReleaseLong != nil {
			h.ReleaseLong(ws.RunID)
		}
		out, err := h.Executor.Collect(ctx, ws)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if out.RunID != ws.RunID || out.State != core.RunStateSucceeded {
			t.Fatalf("Collect state = %s, want succeeded (%+v)", out.State, out)
		}
		if err := h.Executor.Teardown(ctx, ws.RunID); err != nil {
			t.Fatalf("Teardown: %v", err)
		}
		if err := h.Executor.Teardown(ctx, ws.RunID); err != nil {
			t.Fatalf("repeat Teardown must be idempotent: %v", err)
		}
		if out, _ := h.Executor.Collect(ctx, ws); out.State != core.RunStateLost {
			t.Fatalf("Collect after Teardown = %s, want lost", out.State)
		}
	})

	t.Run("stop cancels active run", func(t *testing.T) {
		h := newHarness(t)
		ws, err := h.Executor.Prepare(ctx, h.Spec("kt-3"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Executor.Teardown(context.Background(), ws.RunID) }()
		if _, err := h.Executor.Start(ctx, ws, h.LongCmd(ws)); err != nil {
			t.Fatal(err)
		}
		if err := h.Executor.Stop(ctx, ws.RunID); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		out, err := h.Executor.Collect(ctx, ws)
		if err != nil {
			t.Fatalf("Collect after Stop: %v", err)
		}
		if out.State != core.RunStateCancelled {
			t.Fatalf("state after Stop = %s, want cancelled", out.State)
		}
	})

	t.Run("concurrent runs on distinct ids are race free", func(t *testing.T) {
		h := newHarness(t)
		const n = 4
		errs := make(chan error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				id := core.RunID(fmt.Sprintf("kt-c-%d", idx))
				ws, err := h.Executor.Prepare(ctx, h.Spec(id))
				if err != nil {
					errs <- err
					return
				}
				if _, err := h.Executor.Start(ctx, ws, h.RunCmd(ws)); err != nil {
					_ = h.Executor.Teardown(ctx, id)
					errs <- err
					return
				}
				out, err := h.Executor.Collect(ctx, ws)
				if err == nil && out.State != core.RunStateSucceeded {
					err = fmt.Errorf("run %s state=%s", id, out.State)
				}
				if terr := h.Executor.Teardown(ctx, id); terr != nil && err == nil {
					err = terr
				}
				errs <- err
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	})
}
