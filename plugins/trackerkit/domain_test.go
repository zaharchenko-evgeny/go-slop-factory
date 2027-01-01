package trackerkit_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func TestTrackerkitPluginCELMacrosStateRulesAndDerivedEvents(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(trackerkit.Plugin()); err != nil {
		t.Fatal(err)
	}

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "test",
			Trackers: map[string]core.ProviderConfig{
				"yt": {Adapter: "youtrack", Config: map[string]any{
					"state_rules": map[string]any{"Won't fix": "stop", "To be discussed": "blocked"},
				}},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done", "not-actionable"},
				Waiting: map[string]core.WaitingStageSpec{"blocked": {Wait: `task.last_human_comment_after_bot`}},
				Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "dev", Timeout: "30m"}},
			},
			Rules: []core.RawRule{{
				ID:   "label-match",
				On:   []string{core.EventStageChanged},
				When: `hasLabel("risk:high") && hasPrefix("complexity:")`,
				Do:   []map[string]any{{trackerkit.EffectLabelSet: "tier:strong"}},
			}},
		},
	}

	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	tf := core.TaskFacts{ID: "YT-1", Tracker: "yt", Stage: "in-dev"}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{
		Labels: []string{"risk:high", "complexity:large"},
	})
	effs, _ := core.Decide(cw, core.Facts{Task: tf}, core.Event{Key: "e1", Kind: core.EventStageChanged})
	if len(effs) != 1 || effs[0].Kind != trackerkit.EffectLabelSet || effs[0].Args["value"] != "tier:strong" {
		t.Fatalf("Decide effects = %+v", effs)
	}

	// Derived event for label.set emits label.added.
	devs := core.DerivedEvents(cw, "main", core.TaskRef{Tracker: "yt", ID: "YT-1"}, effs, time.Now())
	if len(devs) != 1 || devs[0].Event.Kind != trackerkit.EventLabelAdded || devs[0].Event.Data["label"] != "tier:strong" {
		t.Fatalf("DerivedEvents = %+v", devs)
	}

	// State rule "Won't fix" -> not-actionable via ReconcileHook.
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{State: "Won't fix"})
	reffs, _ := core.ReconcileDecide(cw, core.Facts{Task: tf}, "main", time.Now())
	if len(reffs) != 1 || reffs[0].Kind != core.EffectStageSet || reffs[0].Args["value"] != "not-actionable" {
		t.Fatalf("ReconcileDecide state rule = %+v", reffs)
	}

	// ValidateHook catches malformed tracker config at validate time.
	badDef := def
	badDef.Factory.Trackers = map[string]core.ProviderConfig{
		"yt": {Adapter: "youtrack", Config: map[string]any{"scoped_prefixes": "not-a-list"}},
	}
	reg.RegisterTracker("youtrack", func(string, core.ProviderConfig) (core.Tracker, error) { return nil, nil })
	cwBad, err := core.Compile(badDef, reg)
	if err != nil {
		t.Fatal(err)
	}
	if errs := core.ValidateAgainstRegistry(cwBad, reg, ""); len(errs) == 0 {
		t.Fatal("expected ValidateAgainstRegistry to report malformed tracker config")
	}
}

func TestTrackerkitDomainFilterMatchesTrackerKeys(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(trackerkit.Plugin()); err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	task := core.TaskFacts{Stage: "in-dev"}
	trackerkit.SetTaskData(&task, trackerkit.TaskInfo{State: "Open", Assignee: "Alice", Labels: []string{"Bug", "ready"}})
	facts := core.Facts{Task: task}
	for _, tc := range []struct {
		key, want string
		data      map[string]any
		match     bool
	}{
		{"label", "ready", nil, true},
		{"label", "x", map[string]any{"label": "x"}, true},
		{"tag", "y", map[string]any{"tag": []any{"x", "y"}}, true},
		{"label", "missing", nil, false},
		{"state", "open", nil, true},
		{"state", "IN-DEV", nil, true},
		{"state", "open", map[string]any{"state": "closed"}, false},
		{"assignee", "alice", nil, true},
		{"assignee", "alice", map[string]any{"assignee": "bob"}, false},
		{"tagsAll", "bug, Ready", nil, true},
		{"tagsAll", "bug,urgent", nil, false},
		{"tagsAny", "urgent,bug", nil, true},
		{"tagsAny", "urgent", nil, false},
		{"tagsNone", "urgent", nil, true},
		{"tagsNone", "urgent,BUG", nil, false},
	} {
		ev := core.Event{Data: tc.data}
		if got := core.MatchFilters(cw, map[string]string{tc.key: tc.want}, ev, facts); got != tc.match {
			t.Errorf("filter %s=%q with %v = %v, want %v", tc.key, tc.want, tc.data, got, tc.match)
		}
	}
}

func TestParseConfigResolvesRelativePathAgainstBaseDir(t *testing.T) {
	base := t.TempDir()
	cfg, err := trackerkit.ParseConfig(core.ProviderConfig{
		Adapter: "markdown",
		BaseDir: base,
		Config:  map[string]any{"path": "tasks"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "tasks"); cfg.Path != want {
		t.Fatalf("cfg.Path = %q, want %q", cfg.Path, want)
	}
	abs := filepath.Join(t.TempDir(), "abs.db")
	cfgAbs, err := trackerkit.ParseConfig(core.ProviderConfig{
		Adapter: "sqlite",
		BaseDir: base,
		Config:  map[string]any{"path": abs},
	})
	if err != nil || cfgAbs.Path != abs {
		t.Fatalf("abs Path = %q, %v; want %q", cfgAbs.Path, err, abs)
	}
}

func TestRequestEventsDecideTrackerEffects(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(trackerkit.Plugin()); err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	facts := core.Facts{Task: core.TaskFacts{ID: "T-1", Tracker: "tr"}}
	for _, tc := range []struct {
		evKind     string
		data       map[string]any
		wantEffect string
		wantVal    any
		wantField  any
	}{
		{trackerkit.EventFieldSetRequested, map[string]any{"field": "Subsystem", "value": "Harbor"}, trackerkit.EffectFieldSet, "Harbor", "Subsystem"},
		{trackerkit.EventStageSetRequested, map[string]any{"value": "blocked"}, core.EffectStageSet, "blocked", nil},
		{trackerkit.EventLabelSetRequested, map[string]any{"value": "factory:local"}, trackerkit.EffectLabelSet, "factory:local", nil},
		{trackerkit.EventLabelUnsetRequested, map[string]any{"value": "factory:local"}, trackerkit.EffectLabelUnset, "factory:local", nil},
	} {
		effs, _ := core.Decide(cw, facts, core.Event{Key: tc.evKind, Kind: tc.evKind, Data: tc.data, Task: core.TaskRef{Tracker: "tr", ID: "T-1"}})
		if len(effs) != 1 || effs[0].Kind != tc.wantEffect || effs[0].Args["value"] != tc.wantVal || effs[0].Args["field"] != tc.wantField {
			t.Fatalf("%s -> %+v", tc.evKind, effs)
		}
	}
}
