// Package kittest is a conformance suite every vcs.VCS implementation must pass.
package kittest

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// Harness gives the conformance suite an initialized VCS adapter plus helpers
// to commit changes on a branch for ReadPR / stale-head / merge testing.
type Harness struct {
	VCS  vcs.VCS
	Repo core.RepoSpec
	// CommitOn commits content on branch (creating branch from Repo.Branch if needed)
	// and pushes/publishes it so ReadPR observes the new head SHA.
	CommitOn func(branch, file, content string) (sha string)

	SkipBranchUpdate bool
}

// Run executes the vcs.VCS conformance suite against fresh harnesses.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	ctx := context.Background()
	eff := func(h Harness, kind, branch string, args, expect map[string]any) core.Effect {
		return core.Effect{
			Key:    kind + "/" + branch,
			Kind:   kind,
			Target: vcs.PRTarget("", h.Repo.Name, branch),
			Args:   args,
			Expect: expect,
		}
	}

	t.Run("read missing pr returns nil and open reads facts", func(t *testing.T) {
		h := newHarness(t)
		pr, err := h.VCS.ReadPR(ctx, h.Repo, "no-such-branch")
		if err != nil || pr != nil {
			t.Fatalf("ReadPR missing = %+v, %v; want nil, nil", pr, err)
		}
		sha := h.CommitOn("feat-1", "main.go", "package main\n")
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPROpen, "feat-1", map[string]any{"title": "Feat 1", "body": "b"}, nil)); err != nil {
			t.Fatalf("pr.open: %v", err)
		}
		// Idempotent repeat open on the same branch succeeds.
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPROpen, "feat-1", map[string]any{"title": "Feat 1"}, nil)); err != nil {
			t.Fatalf("repeat pr.open: %v", err)
		}
		pr, err = h.VCS.ReadPR(ctx, h.Repo, "feat-1")
		if err != nil || pr == nil {
			t.Fatalf("ReadPR open = %+v, %v", pr, err)
		}
		if pr.Number <= 0 || pr.Branch != "feat-1" || pr.Merged || pr.Head != sha {
			t.Fatalf("unexpected PRFacts: %+v (want head %q)", pr, sha)
		}
	})

	t.Run("review put, preconditions, mirror stage and reviewers", func(t *testing.T) {
		h := newHarness(t)
		sha := h.CommitOn("feat-2", "a.go", "v1\n")
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPROpen, "feat-2", map[string]any{"title": "Feat 2"}, nil)); err != nil {
			t.Fatal(err)
		}
		var pe *core.PreconditionError
		err := h.VCS.Apply(ctx, eff(h, vcs.EffectReviewPut, "feat-2", map[string]any{"verdict": "approve", "focus": "full", "body": "lgtm"}, map[string]any{"head": "stale-sha"}))
		if !errors.As(err, &pe) {
			t.Fatalf("stale review.put err = %v, want PreconditionError", err)
		}
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectReviewPut, "feat-2", map[string]any{"verdict": "approve", "focus": "full", "body": "lgtm"}, map[string]any{"head": sha})); err != nil {
			t.Fatalf("review.put: %v", err)
		}
		pr, err := h.VCS.ReadPR(ctx, h.Repo, "feat-2")
		if err != nil || pr == nil || !pr.ApprovedAtHead || len(pr.Reviews) == 0 {
			t.Fatalf("after review.put: %+v err=%v", pr, err)
		}
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPRRequestReviewers, "feat-2", map[string]any{"reviewers": []any{"alice"}}, nil)); err != nil {
			t.Fatalf("pr.request_reviewers: %v", err)
		}
		for i := 0; i < 2; i++ {
			if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPRMirrorStage, "feat-2", map[string]any{"value": "in-review"}, nil)); err != nil {
				t.Fatalf("pr.mirror_stage %d: %v", i, err)
			}
		}
		if !h.SkipBranchUpdate {
			err := h.VCS.Apply(ctx, eff(h, vcs.EffectBranchUpdate, "feat-2", nil, map[string]any{"head": "stale-sha"}))
			if !errors.As(err, &pe) {
				t.Fatalf("stale branch.update err = %v, want PreconditionError", err)
			}
			if err := h.VCS.Apply(ctx, eff(h, vcs.EffectBranchUpdate, "feat-2", nil, map[string]any{"head": sha})); err != nil {
				t.Fatalf("branch.update: %v", err)
			}
		}
	})

	t.Run("merge enforces head precondition and marks merged", func(t *testing.T) {
		h := newHarness(t)
		sha := h.CommitOn("feat-3", "b.go", "v1\n")
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPROpen, "feat-3", map[string]any{"title": "Feat 3"}, nil)); err != nil {
			t.Fatal(err)
		}
		var pe *core.PreconditionError
		err := h.VCS.Apply(ctx, eff(h, vcs.EffectMerge, "feat-3", nil, map[string]any{"head": "wrong-sha"}))
		if !errors.As(err, &pe) {
			t.Fatalf("stale merge err = %v, want PreconditionError", err)
		}
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectMerge, "feat-3", nil, map[string]any{"head": sha})); err != nil {
			t.Fatalf("merge: %v", err)
		}
		pr, err := h.VCS.ReadPR(ctx, h.Repo, "feat-3")
		if err != nil || pr == nil || !pr.Merged {
			t.Fatalf("after merge: %+v err=%v", pr, err)
		}
		// Post-merge review/merge rejects closed PR; mirror_stage tolerates merged PR.
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectMerge, "feat-3", nil, nil)); err == nil {
			t.Fatal("expected error merging already-merged PR")
		}
	})

	t.Run("unsupported effect errors and concurrent reads/applies are race free", func(t *testing.T) {
		h := newHarness(t)
		sha := h.CommitOn("feat-4", "c.go", "v1\n")
		if err := h.VCS.Apply(ctx, eff(h, vcs.EffectPROpen, "feat-4", map[string]any{"title": "Feat 4"}, nil)); err != nil {
			t.Fatal(err)
		}
		if err := h.VCS.Apply(ctx, eff(h, "bogus.effect", "feat-4", nil, nil)); err == nil {
			t.Fatal("expected error for unsupported effect")
		}
		const workers = 6
		errs := make(chan error, 2*workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, err := h.VCS.ReadPR(ctx, h.Repo, "feat-4")
				errs <- err
			}()
			go func(idx int) {
				defer wg.Done()
				errs <- h.VCS.Apply(ctx, eff(h, vcs.EffectReviewPut, "feat-4",
					map[string]any{"verdict": "comment", "focus": "f", "body": "note"},
					map[string]any{"head": sha}))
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
