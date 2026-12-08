package plugins_test

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

func TestRegisterAllRegistersEveryBuiltIn(t *testing.T) {
	r := core.NewRegistry()
	if err := plugins.RegisterAll(r); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		what      string
		got, want []string
	}{
		{"trackers", r.ListTrackers(), []string{"exec", "github-issues", "markdown", "sqlite", "youtrack"}},
		{"journals", r.ListJournals(), []string{"none", "sqlite"}},
		{"vcs", r.ListVCS(), []string{"exec", "github", "local-git"}},
		{"agents", r.ListAgents(), []string{"claude", "codex", "junie", "pi", "shell"}},
		{"executors", r.ListExecutors(), []string{"docker", "docker-sandbox", "worktree"}},
		{"surfaces", r.ListSurfaces(), []string{"air", "local"}},
		{"effect handlers", r.ListEffectHandlers(), []string{"air", "exec", "jsonl", "notifications", "webhook"}},
		{"observers", r.ListObservers(), []string{"decisions", "jsonl", "otel"}},
		{"evaluators", r.ListEvaluators(), []string{"harbor"}},
		{"run_stats", r.ListRunStats(), []string{"air", "sqlite"}},
		{"notification channels", notifications.ListChannels(r), []string{"exec", "slack", "webhook"}},
		{"event sources", core.ListEventSources(r), []string{"cron", "github-vcs", "webhook"}},
	}
	for _, c := range checks {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.what, c.got, c.want)
		}
	}
	if got := len(r.ListPlugins()); got != len(plugins.All()) {
		t.Errorf("registered %d plugins, bundle has %d", got, len(plugins.All()))
	}
}

func TestPluginNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range plugins.All() {
		if seen[p.Name()] {
			t.Errorf("duplicate plugin name %q", p.Name())
		}
		seen[p.Name()] = true
	}
}

func TestRegisterAllTwiceReportsDuplicates(t *testing.T) {
	r := core.NewRegistry()
	if err := plugins.RegisterAll(r); err != nil {
		t.Fatal(err)
	}
	if err := plugins.RegisterAll(r); err == nil {
		t.Fatal("registering the bundle twice must fail")
	}
}

func TestSurfacesAndExecutorsAreConstructible(t *testing.T) {
	r := core.NewRegistry()
	if err := plugins.RegisterAll(r); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"local", "air"} {
		s, err := r.NewSurface(typ, core.SurfaceConfig{Type: typ})
		if err != nil || s.Name() != typ {
			t.Errorf("surface %s: %v", typ, err)
		}
	}
}
