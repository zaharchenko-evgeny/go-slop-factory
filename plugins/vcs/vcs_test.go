package vcs_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type fakeVCS struct {
	name    string
	pr      *vcs.PRFacts
	applied []core.Effect
}

func (f *fakeVCS) Name() string { return f.name }
func (f *fakeVCS) ReadPR(_ context.Context, _ core.RepoSpec, _ string) (*vcs.PRFacts, error) {
	return f.pr, nil
}
func (f *fakeVCS) PushBranch(_ context.Context, _, _ string) (string, error) { return "sha1", nil }
func (f *fakeVCS) Apply(_ context.Context, eff core.Effect) error {
	f.applied = append(f.applied, eff)
	return nil
}

type fakeTracker struct {
	name string
	task core.TaskFacts
}

func (t *fakeTracker) Name() string { return t.name }
func (t *fakeTracker) ReadTask(_ context.Context, _ core.TaskRef) (core.TaskFacts, error) {
	return t.task, nil
}
func (t *fakeTracker) ListActive(_ context.Context, _ map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (t *fakeTracker) EnsureStages(_ context.Context, _ []string) error { return nil }
func (t *fakeTracker) Apply(_ context.Context, _ core.Effect) error     { return nil }
func (t *fakeTracker) Poll(_ context.Context, _ map[string]string, _ time.Time) ([]core.Event, error) {
	return nil, nil
}

func TestVCSPluginFactProviderTargetHandlerAndPreconditions(t *testing.T) {
	fv := &fakeVCS{
		name: "gh",
		pr:   &vcs.PRFacts{Number: 7, Repo: "app", Branch: "factory/t-1-fix", Head: "abc123", CI: "green"},
	}
	ft := &fakeTracker{name: "tr", task: core.TaskFacts{ID: "T-1", Tracker: "tr", Title: "fix", Stage: "in-review"}}

	reg := core.NewRegistry()
	if err := reg.Register(vcs.Plugin()); err != nil {
		t.Fatal(err)
	}
	reg.RegisterTracker("fake-tr", func(string, core.ProviderConfig) (core.Tracker, error) { return ft, nil })
	vcs.RegisterAdapter(reg, "fake-vcs", func(string, vcs.Config) (vcs.VCS, error) { return fv, nil })

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:     "test",
			Trackers: map[string]core.ProviderConfig{"tr": {Adapter: "fake-tr"}},
			VCS:      map[string]core.ProviderConfig{"gh": {Adapter: "fake-vcs"}},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Tracker: "tr", VCS: "gh", Repos: []core.RepoSpec{{Name: "app", URL: "https://example/app.git", Write: true}}},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Working: map[string]core.WorkingStageSpec{"in-review": {Node: "rev", Timeout: "10m"}},
			},
			Rules: []core.RawRule{{
				ID:   "approve",
				On:   []string{core.EventStageChanged},
				When: `pr != null && pr.ci == "green"`,
				Do: []map[string]any{
					{vcs.EffectReviewPut: map[string]any{"verdict": "approve", "focus": "full", "expect": map[string]any{"head": "$pr.head"}}},
				},
			}},
		},
	}

	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) > 0 {
		t.Fatalf("ValidateAgainstRegistry: %v", errs)
	}
	eng, err := core.NewEngine(cw, reg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	ev := core.Event{Key: "e1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "tr", ID: "T-1"}}
	res, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{})
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if got := vcs.PRFromFacts(res.Facts); got == nil || got.Head != "abc123" {
		t.Fatalf("PRFromFacts = %+v, want head abc123", got)
	}
	if len(fv.applied) != 1 || fv.applied[0].Kind != vcs.EffectReviewPut {
		t.Fatalf("applied = %+v, want 1 review.put", fv.applied)
	}
	if vcs.TargetRepo(fv.applied[0]) != "app" || vcs.TargetBranch(fv.applied[0]) != "factory/t-1-fix" {
		t.Fatalf("unexpected PR target attrs: %+v", fv.applied[0].Target)
	}

	// Precondition failure when PR head moved.
	stale := fv.applied[0]
	stale.Expect["head"] = "old-sha"
	if _, err := eng.ApplyEffects(context.Background(), "main", res.Facts, []core.Effect{stale}, nil); err == nil {
		t.Fatal("expected PreconditionError on stale head")
	}

	// Derived event for review.put emits pr.reviewed.
	devs := core.DerivedEvents(cw, "main", ev.Task, fv.applied, time.Now())
	if len(devs) != 1 || devs[0].Kind != vcs.EventPRReviewed || devs[0].Data["verdict"] != "approve" {
		t.Fatalf("derived events = %+v", devs)
	}

	// Non-VCS effect explicitly targeting "pr" gets repo/branch attrs via TargetResolver and checks global head alias.
	prCommentDef := def
	prCommentDef.Workflow.Rules = []core.RawRule{{
		ID: "pr-comment", On: []string{core.EventManual},
		Do: []map[string]any{{"comment.put": map[string]any{"on": "pr", "body": "$5 off", "expect": map[string]any{"head": "$pr.head"}}}},
	}}
	cw2, err := core.Compile(prCommentDef, reg)
	if err != nil {
		t.Fatalf("Compile pr-comment: %v", err)
	}
	effs, _ := core.Decide(cw2, res.Facts, core.Event{Key: "m1", Kind: core.EventManual, Environment: "main", Task: ev.Task})
	if len(effs) != 1 || effs[0].Target.Kind != "pr" || vcs.TargetRepo(effs[0]) != "app" || vcs.TargetBranch(effs[0]) != "factory/t-1-fix" {
		t.Fatalf("TargetResolver failed for non-VCS effect on pr: %+v", effs)
	}
	if effs[0].Args["body"] != "$5 off" {
		t.Fatalf("literal dollar string clobbered: %v", effs[0].Args["body"])
	}
	if effs[0].Expect["head"] != "abc123" {
		t.Fatalf("head expect = %v", effs[0].Expect["head"])
	}
}
