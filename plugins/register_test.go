package plugins_test

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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

func TestEveryRegisteredProviderHasValidDocAndExamples(t *testing.T) {
	r := core.NewRegistry()
	if err := plugins.RegisterAll(r); err != nil {
		t.Fatal(err)
	}

	providers := map[string][]string{
		core.DocKindTracker:             r.ListTrackers(),
		core.DocKindJournal:             r.ListJournals(),
		core.DocKindVCS:                 r.ListVCS(),
		core.DocKindAgent:               r.ListAgents(),
		core.DocKindExecutor:            r.ListExecutors(),
		core.DocKindSurface:             r.ListSurfaces(),
		core.DocKindEffectHandler:       r.ListEffectHandlers(),
		core.DocKindNotificationChannel: notifications.ListChannels(r),
		core.DocKindEventSource:         core.ListEventSources(r),
	}

	expected := map[string]bool{}
	for kind, names := range providers {
		for _, name := range names {
			expected[kind+"/"+name] = true
			doc, ok := core.LookupProviderDoc(r, kind, name)
			if !ok {
				t.Errorf("missing ProviderDoc for %s/%s", kind, name)
				continue
			}
			if strings.TrimSpace(doc.Summary) == "" {
				t.Errorf("%s/%s: empty Summary", kind, name)
			}
			if strings.TrimSpace(doc.ConfigPath) == "" {
				t.Errorf("%s/%s: empty ConfigPath", kind, name)
			}
			if strings.TrimSpace(doc.Doc) == "" {
				t.Errorf("%s/%s: empty Doc", kind, name)
			}

			factoryBlocks := core.ExtractFencedYAML(doc.Doc, "factory")
			workflowBlocks := core.ExtractFencedYAML(doc.Doc, "workflow")
			if len(factoryBlocks)+len(workflowBlocks) == 0 {
				t.Errorf("%s/%s: doc must include at least one ```yaml factory or ```yaml workflow example", kind, name)
			}
			for i, src := range factoryBlocks {
				var fc core.FactoryConfig
				dec := yaml.NewDecoder(strings.NewReader(src))
				dec.KnownFields(true)
				if err := dec.Decode(&fc); err != nil {
					t.Errorf("%s/%s factory example #%d invalid: %v\n%s", kind, name, i+1, err, src)
				}
			}
			for i, src := range workflowBlocks {
				var wc core.WorkflowConfig
				dec := yaml.NewDecoder(strings.NewReader(src))
				dec.KnownFields(true)
				if err := dec.Decode(&wc); err != nil {
					t.Errorf("%s/%s workflow example #%d invalid: %v\n%s", kind, name, i+1, err, src)
				}
			}
		}
	}

	for _, doc := range core.ListProviderDocs(r, "") {
		if !expected[doc.Kind+"/"+doc.Name] {
			t.Errorf("orphan ProviderDoc %s/%s has no matching registered provider", doc.Kind, doc.Name)
		}
	}
}
