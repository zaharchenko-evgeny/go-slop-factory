package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func scopedEngine(t *testing.T, task core.TaskFacts) *core.Engine {
	t.Helper()
	def := sampleDefinition(t)
	def.Factory.Environments = map[string]core.EnvironmentSpec{
		"a-intake":     {Tracker: "lme"}, // unscoped fallback that sorts first
		"harbor-infra": {Tracker: "lme", Scope: map[string]string{"Subsystem": "Harbor"}},
	}
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, testRegistry(), core.EngineOptions{
		Trackers: map[string]core.Tracker{"lme": &stubTracker{name: "lme", task: task}},
		Now:      time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestResolveEnvironmentPrefersScopedMatch(t *testing.T) {
	ctx := context.Background()
	harbor := scopedEngine(t, core.TaskFacts{ID: "LME-1", Fields: map[string]string{"Subsystem": "Harbor"}})
	env, spec, tracker, err := harbor.ResolveEnvironment(ctx, "", "", "LME-1")
	if err != nil || env != "harbor-infra" || tracker != "lme" || spec.Scope["Subsystem"] != "Harbor" {
		t.Fatalf("scoped task: env=%q tracker=%q err=%v", env, tracker, err)
	}

	other := scopedEngine(t, core.TaskFacts{ID: "LME-2", Fields: map[string]string{"Subsystem": "Other"}})
	if env, _, _, err = other.ResolveEnvironment(ctx, "", "lme", "LME-2"); err != nil || env != "a-intake" {
		t.Fatalf("unmatched task: env=%q err=%v, want the unscoped fallback", env, err)
	}

	// An explicit environment always wins and fills the tracker.
	if env, _, tracker, err = other.ResolveEnvironment(ctx, "harbor-infra", "", "LME-2"); err != nil || env != "harbor-infra" || tracker != "lme" {
		t.Fatalf("explicit env: env=%q tracker=%q err=%v", env, tracker, err)
	}
	if _, _, _, err = other.ResolveEnvironment(ctx, "nope", "", ""); err == nil {
		t.Fatal("unknown environment must fail")
	}

	// No task: first sorted environment on the tracker.
	if env, _, _, err = harbor.ResolveEnvironment(ctx, "", "lme", ""); err != nil || env != "a-intake" {
		t.Fatalf("no task: env=%q err=%v", env, err)
	}
	if _, _, _, err = harbor.ResolveEnvironment(ctx, "", "other-tracker", "LME-1"); err == nil {
		t.Fatal("a tracker without environments must fail")
	}
}

func TestCanonicalBranchUsesDefaultsPattern(t *testing.T) {
	eng := scopedEngine(t, core.TaskFacts{})
	if got := core.CanonicalBranch(eng.Workflow().Definition, "", core.TaskFacts{ID: "LME-7", Title: "Fix it"}); got != "ez/factory/lme-7-fix-it" {
		t.Fatalf("CanonicalBranch = %q", got)
	}
}

func TestOutcomeReportToRunFacts(t *testing.T) {
	rep := core.OutcomeReport{Node: "n", Outcome: "done", Note: "x", Data: map[string]any{"failing_check": "lint", "size_estimate": 3}}
	rf := rep.ToRunFacts()
	if rf.Node != "n" || rf.Outcome != "done" || rf.Note != "x" || rf.Data["failing_check"] != "lint" || rf.Data["size_estimate"] != 3 {
		t.Fatalf("RunFacts = %+v", rf)
	}
	rf.Data["failing_check"] = "mutated"
	if rep.DataString("failing_check") != "lint" {
		t.Fatal("ToRunFacts must copy Data")
	}
}
