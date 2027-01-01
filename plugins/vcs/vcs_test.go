package vcs_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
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
	reg.RegisterDomain(core.Domain{Name: "tracker-comments", Effects: []core.EffectSpec{{Kind: "comment.put"}}})
	reg.RegisterTracker("fake-tr", func(string, core.ProviderConfig) (core.Tracker, error) { return ft, nil })
	vcs.RegisterAdapter(reg, "fake-vcs", func(string, vcs.Config) (vcs.VCS, error) { return fv, nil })

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:     "test",
			Trackers: map[string]core.ProviderConfig{"tr": {Adapter: "fake-tr"}},
			Config:   map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: "fake-vcs"}}},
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
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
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
	if len(devs) != 1 || devs[0].Event.Kind != vcs.EventPRReviewed || devs[0].Event.Data["verdict"] != "approve" {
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

func vcsWorkflow(t *testing.T, def core.Definition) (*core.CompiledWorkflow, *core.Registry) {
	t.Helper()
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{vcs.Plugin(), runtimekit.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	return cw, reg
}

func TestVCSDomainFilterMatchesPRKeys(t *testing.T) {
	cw, _ := vcsWorkflow(t, core.Definition{Factory: core.FactoryConfig{Name: "f"}})
	facts := core.Facts{}
	vcs.SetPRFacts(&facts, &vcs.PRFacts{Author: "Alice"})
	for _, tc := range []struct {
		key, want string
		data      map[string]any
		match     bool
	}{
		{"review_state", "changes_requested", map[string]any{"review_state": "CHANGES_REQUESTED"}, true},
		{"review_state", "approved", map[string]any{"review_state": "changes_requested"}, false},
		{"reviewer", "bob", nil, false},
		{"requested_reviewer", "bob", map[string]any{"requested_reviewer": "Bob"}, true},
		{"is_pr_draft", "false", map[string]any{"is_pr_draft": false}, true},
		{"pr_author", "alice", nil, true}, // read from PR facts
		{"pr_author", "alice", map[string]any{"pr_author": "carol"}, false},
		{"workflow_name", "build", map[string]any{"workflow_name": "CI / Build and test"}, true},
		{"job_name", "lint", map[string]any{"job_name": "unit"}, false},
	} {
		ev := core.Event{Data: tc.data}
		if got := core.MatchFilters(cw, map[string]string{tc.key: tc.want}, ev, facts); got != tc.match {
			t.Errorf("filter %s=%q with %v = %v, want %v", tc.key, tc.want, tc.data, got, tc.match)
		}
	}
	if core.MatchFilters(cw, map[string]string{"pr_author": "alice"}, core.Event{}, core.Facts{}) {
		t.Error("pr_author matched without PR facts")
	}
}

func TestVCSValidateBranchPatterns(t *testing.T) {
	base := func() core.Definition {
		return core.Definition{
			Factory: runtimekit.Set(core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Settings: map[string]any{"branch_pattern": "env/{ticket}-{slug}"}}}}, runtimekit.Declared{Agents: map[string]runtimekit.AgentSpec{"a": {}}, Defaults: runtimekit.DefaultsConfig{Settings: map[string]any{"branch_pattern": "ez/{ticket}-{slug}"}}}),
			Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
				"impl":   {Agent: "a", Config: map[string]any{"output": "push-to-source"}, Settings: map[string]any{"branch_pattern": "env/{ticket}-{slug}--{node}"}},
				"select": {Agent: "a", Config: map[string]any{"output": "create-pr"}},
			}},
		}
	}
	branchErrs := func(def core.Definition) []error {
		cw, reg := vcsWorkflow(t, def)
		var out []error
		for _, err := range core.ValidateAgainstRegistry(cw, reg, "") {
			if strings.Contains(err.Error(), "branch_pattern") {
				out = append(out, err)
			}
		}
		return out
	}
	if errs := branchErrs(base()); len(errs) != 0 {
		t.Fatalf("valid definition: %v", errs)
	}
	for name, mutate := range map[string]func(*core.Definition){
		"defaults {node}": func(d *core.Definition) {
			d.Factory = runtimekit.Set(d.Factory, runtimekit.Declared{Agents: map[string]runtimekit.AgentSpec{"a": {}}, Defaults: runtimekit.DefaultsConfig{Settings: map[string]any{"branch_pattern": "ez/{ticket}--{node}"}}})
		},
		"workflow {node}": func(d *core.Definition) {
			d.Workflow.Settings.Extra = map[string]any{"branch_pattern": "wf/{ticket}--{node}"}
		},
		"environment {node}": func(d *core.Definition) {
			d.Factory.Environments["main"].Settings["branch_pattern"] = "env/{ticket}--{node}"
		},
		"create-pr {node}": func(d *core.Definition) {
			d.Workflow.Nodes["select"] = core.NodeSpec{Agent: "a", Config: map[string]any{"output": "create-pr"}, Settings: map[string]any{"branch_pattern": "env/{ticket}--{node}"}}
		},
		"create-pr other pattern": func(d *core.Definition) {
			d.Workflow.Nodes["select"] = core.NodeSpec{Agent: "a", Config: map[string]any{"output": "create-pr"}, Settings: map[string]any{"branch_pattern": "other/{ticket}"}}
		},
	} {
		def := base()
		mutate(&def)
		if errs := branchErrs(def); len(errs) == 0 {
			t.Errorf("%s: expected a branch_pattern error", name)
		}
	}
}

func TestParseConfigCopiesRawAndNewRuntimeClosesOpenedOnFailure(t *testing.T) {
	pc := core.ProviderConfig{
		Adapter: "exec",
		Config:  map[string]any{"command": "my-vcs", "custom_flag": true},
	}
	cfg, err := vcs.ParseConfig(pc)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Adapter != "exec" || cfg.Raw["command"] != "my-vcs" || cfg.Raw["custom_flag"] != true {
		t.Fatalf("cfg.Raw = %v", cfg.Raw)
	}
	pc.Config["custom_flag"] = false
	if cfg.Raw["custom_flag"] != true {
		t.Fatal("ParseConfig must clone Raw so mutations to ProviderConfig.Config do not leak")
	}

	reg := core.NewRegistry()
	if err := reg.Register(vcs.Plugin()); err != nil {
		t.Fatal(err)
	}
	closed := false
	vcs.RegisterAdapter(reg, "closable", func(name string, _ vcs.Config) (vcs.VCS, error) {
		return &closableFakeVCS{fakeVCS: fakeVCS{name: name}, onClose: func() { closed = true }}, nil
	})
	vcs.RegisterAdapter(reg, "failing", func(string, vcs.Config) (vcs.VCS, error) {
		return nil, context.DeadlineExceeded
	})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{
			Name: "f",
			Config: map[string]any{"vcs": map[string]core.ProviderConfig{
				"a_ok":   {Adapter: "closable"},
				"b_fail": {Adapter: "failing"},
			}},
		},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.NewEngine(cw, reg, core.EngineOptions{}); err == nil {
		t.Fatal("expected NewEngine error when b_fail fails")
	}
	if !closed {
		t.Fatal("expected already-initialized VCS adapter to be closed when subsequent adapter fails")
	}
}

type closableFakeVCS struct {
	fakeVCS
	onClose func()
}

func (c *closableFakeVCS) Close() error {
	c.onClose()
	return nil
}

type perRepoFakeVCS struct {
	fakeVCS
	byRepo map[string]*vcs.PRFacts
}

func (p *perRepoFakeVCS) ReadPR(_ context.Context, repo core.RepoSpec, _ string) (*vcs.PRFacts, error) {
	return p.byRepo[repo.Name], nil
}

func TestVCSRuntimeReadFindsPRInSecondWritableRepo(t *testing.T) {
	fv := &perRepoFakeVCS{
		fakeVCS: fakeVCS{name: "gh"},
		byRepo: map[string]*vcs.PRFacts{
			"b": {Number: 42, Repo: "b", Branch: "factory/t-2-fix", Head: "def456", CI: "green"},
		},
	}
	reg := core.NewRegistry()
	if err := reg.Register(vcs.Plugin()); err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{
			Name: "f",
			Environments: map[string]core.EnvironmentSpec{
				"multi": {
					VCS: "gh",
					Repos: []core.RepoSpec{
						{Name: "a", URL: "https://example/a.git", Write: true},
						{Name: "b", URL: "https://example/b.git", Write: true},
					},
				},
			},
		},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	rt := vcs.NewRuntime(cw, map[string]vcs.VCS{"gh": fv})
	got, err := rt.Read(context.Background(), "multi", cw.Definition.Factory.Environments["multi"], core.TaskRef{ID: "T-2"}, core.Facts{
		Task: core.TaskFacts{ID: "T-2", Title: "fix"},
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	pr, ok := got.(*vcs.PRFacts)
	if !ok || pr == nil || pr.Number != 42 || pr.Repo != "b" {
		t.Fatalf("got %#v, want PR #42 on repo b", got)
	}
}
