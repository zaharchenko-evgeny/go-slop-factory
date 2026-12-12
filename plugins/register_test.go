package plugins_test

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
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
		{"vcs", vcs.ListAdapters(r), []string{"exec", "github", "local-git"}},
		{"agents", runtimekit.ListAgents(r), []string{"claude", "codex", "command", "junie", "pi", "shell"}},
		{"executors", runtimekit.ListExecutors(r), []string{"docker", "docker-sandbox", "pod", "worktree"}},
		{"surfaces", r.ListSurfaces(), []string{"air", "kubernetes", "local"}},
		{"effect handlers", r.ListEffectHandlers(), []string{"air", "ask", "exec", "jsonl", "notifications", "webhook"}},
		{"observers", r.ListObservers(), []string{"decisions", "jsonl", "otel"}},
		{"evaluators", core.ListSlot(r, evalkit.Slot), []string{"harbor"}},
		{"run_stats", r.ListRunStats(), []string{"air", "sqlite"}},
		{"notification channels", notifications.ListChannels(r), []string{"exec", "slack", "webhook"}},
		{"event sources", core.ListEventSources(r), []string{"cron", "exec", "github-vcs", "webhook"}},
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

func TestRegistrationOrderDoesNotMatter(t *testing.T) {
	snapshot := func(ps []core.Plugin) []string {
		r := core.NewRegistry()
		for _, p := range ps {
			if err := r.Register(p); err != nil {
				t.Fatal(err)
			}
		}
		cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, r)
		if err != nil {
			t.Fatal(err)
		}
		out := append(r.ListEffectKinds(), cw.ProbeKinds...)
		out = append(out, cw.WaitWakeEvents...)
		for _, topic := range []string{"workflow", "effects", "events"} {
			ct, _ := core.DescribeCoreTopic(r, topic)
			out = append(out, ct.Doc)
		}
		return out
	}
	all := plugins.All()
	reversed := slices.Clone(all)
	slices.Reverse(reversed)
	if got, want := snapshot(reversed), snapshot(all); !reflect.DeepEqual(got, want) {
		t.Fatalf("reverse order differs:\n%v\nwant\n%v", got, want)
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
		core.DocKindVCS:                 vcs.ListAdapters(r),
		core.DocKindAgent:               runtimekit.ListAgents(r),
		core.DocKindExecutor:            runtimekit.ListExecutors(r),
		core.DocKindSurface:             r.ListSurfaces(),
		core.DocKindEffectHandler:       r.ListEffectHandlers(),
		core.DocKindObserver:            r.ListObservers(),
		core.DocKindEvaluator:           core.ListSlot(r, evalkit.Slot),
		core.DocKindRunStats:            r.ListRunStats(),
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
			exercised := map[string]bool{}
			// stub collects what the doc's factory examples declare, so its workflow examples compile against them.
			stub := core.FactoryConfig{Name: "stub"}
			stubAgents := map[string]runtimekit.AgentSpec{}
			for i, src := range factoryBlocks {
				label := fmt.Sprintf("%s/%s factory example #%d", kind, name, i+1)
				var fc core.FactoryConfig
				dec := yaml.NewDecoder(strings.NewReader(src))
				dec.KnownFields(true)
				if err := dec.Decode(&fc); err != nil {
					t.Errorf("%s invalid: %v\n%s", label, err, src)
					continue
				}
				constructExample(t, r, label, core.Definition{Factory: fc}, exercised)
				maps.Copy(stubAgents, runtimekit.Config(core.Definition{Factory: fc}).Agents)
				if hooks, ok := fc.Config[triggerkit.SectionWebhooks].(map[string]any); ok {
					if stub.Config == nil {
						stub.Config = map[string]any{triggerkit.SectionWebhooks: map[string]any{}}
					}
					maps.Copy(stub.Config[triggerkit.SectionWebhooks].(map[string]any), hooks)
				}
				if len(fc.Environments) > 0 {
					if stub.Environments == nil {
						stub.Environments = map[string]core.EnvironmentSpec{}
					}
					maps.Copy(stub.Environments, fc.Environments)
				}
			}
			for i, src := range workflowBlocks {
				label := fmt.Sprintf("%s/%s workflow example #%d", kind, name, i+1)
				var wc core.WorkflowConfig
				dec := yaml.NewDecoder(strings.NewReader(src))
				dec.KnownFields(true)
				if err := dec.Decode(&wc); err != nil {
					t.Errorf("%s invalid: %v\n%s", label, err, src)
					continue
				}
				agents := maps.Clone(stubAgents)
				for _, n := range wc.Nodes {
					if _, ok := agents[n.Agent]; !ok && n.Agent != "" {
						agents[n.Agent] = runtimekit.AgentSpec{Harness: "shell"}
					}
				}
				def := core.Definition{Factory: runtimekit.Set(stub, runtimekit.Declared{Agents: agents}), Workflow: wc}
				if _, err := core.Compile(def, r); err != nil {
					t.Errorf("%s does not compile: %v\n%s", label, err, src)
					continue
				}
				constructEventSources(t, r, label, def, exercised)
			}
			if !exercised[kind+"/"+name] {
				t.Errorf("%s/%s: no doc example configures this provider (exercised: %v)", kind, name, slices.Sorted(maps.Keys(exercised)))
			}
		}
	}

	for _, doc := range core.ListProviderDocs(r, "") {
		if !expected[doc.Kind+"/"+doc.Name] {
			t.Errorf("orphan ProviderDoc %s/%s has no matching registered provider", doc.Kind, doc.Name)
		}
	}
}

// strictKitConfig decodes the inline provider keys into the kit's config struct, rejecting unknown keys
// that ProviderConfig.Decode would silently drop.
func strictKitConfig(pc core.ProviderConfig, dst any) error {
	raw, err := yaml.Marshal(pc.Config)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil && err != io.EOF {
		return err
	}
	return nil
}

// tempPath returns a copy of cfg with a relative cfg[key] moved under t.TempDir().
func tempPath(t *testing.T, cfg map[string]any, key string) map[string]any {
	p, _ := cfg[key].(string)
	if p == "" {
		return cfg
	}
	cfg = maps.Clone(cfg)
	cfg[key] = filepath.Join(t.TempDir(), p)
	return cfg
}

// constructExample builds every provider a factory example declares through the real registered
// constructors, and records each (kind/name) it configured in exercised. Paths go under t.TempDir().
func constructExample(t *testing.T, r *core.Registry, label string, def core.Definition, exercised map[string]bool) {
	t.Helper()
	fc := def.Factory
	fail := func(what string, err error) { t.Errorf("%s: %s: %v", label, what, err) }
	for name, cfg := range fc.Trackers {
		exercised[core.DocKindTracker+"/"+cfg.Adapter] = true
		if err := strictKitConfig(cfg, &trackerkit.Config{}); err != nil {
			fail("tracker "+name, err)
		}
		cfg.Config = tempPath(t, cfg.Config, "path")
		tr, err := r.NewTracker(name, cfg)
		if err != nil {
			fail("tracker "+name, err)
		}
		closeLater(t, tr)
	}
	vcsProviders, err := vcs.Providers(fc)
	if err != nil {
		fail("vcs section", err)
	}
	for name, cfg := range vcsProviders {
		exercised[core.DocKindVCS+"/"+cfg.Adapter] = true
		if err := strictKitConfig(cfg, &vcs.Config{}); err != nil {
			fail("vcs "+name, err)
		}
		cfg.Config = tempPath(t, cfg.Config, "base_dir")
		v, err := vcs.NewAdapter(r, name, cfg)
		if err != nil {
			fail("vcs "+name, err)
		}
		closeLater(t, v)
	}
	for name, cfg := range fc.Surfaces {
		exercised[core.DocKindSurface+"/"+cfg.Type] = true
		s, err := r.NewSurface(name, cfg)
		if err != nil {
			fail("surface "+name, err)
		}
		closeLater(t, s)
		if es, ok := s.(runtimekit.ExecutorSurface); ok && es.ExecutorName() != "" {
			if _, ok := runtimekit.Config(def).Executors[es.ExecutorName()]; !ok {
				fail("surface "+name, fmt.Errorf("unknown executor %q", es.ExecutorName()))
			}
		}
		if cfg.Journal != "" {
			exercised[core.DocKindJournal+"/"+cfg.Journal] = true
			extra, _ := cfg.Config["extra"].(map[string]any)
			j, err := r.NewJournal(cfg.Journal, core.JournalConfig{Path: filepath.Join(t.TempDir(), "journal.db"), Extra: extra})
			if err != nil {
				fail("journal "+cfg.Journal, err)
			}
			closeLater(t, j)
		}
		if cfg.RunStats != "" {
			exercised[core.DocKindRunStats+"/"+cfg.RunStats] = true
			extra, _ := cfg.Config["extra"].(map[string]any)
			extra = maps.Clone(extra)
			if pid, ok := cfg.Config["project_id"].(string); ok && pid != "" {
				if extra == nil {
					extra = map[string]any{}
				}
				extra["project_id"] = pid
			}
			rs, err := r.NewRunStats(cfg.RunStats, core.RunStatsConfig{
				Path:  filepath.Join(t.TempDir(), "run_stats.db"),
				Extra: extra,
			})
			if err != nil {
				fail("run_stats "+cfg.RunStats, err)
			}
			closeLater(t, rs)
		}
	}
	if fc.Surface != "" {
		if _, ok := fc.Surfaces[fc.Surface]; !ok && !r.HasSurface(fc.Surface) {
			fail("surface", fmt.Errorf("unknown surface %q", fc.Surface))
		}
	}
	for name, cfg := range runtimekit.Config(def).Executors {
		exercised[core.DocKindExecutor+"/"+cfg.Type] = true
		ex, err := runtimekit.NewExecutor(r, name, cfg)
		if err != nil {
			fail("executor "+name, err)
		}
		closeLater(t, ex)
	}
	rk := runtimekit.Config(def)
	if h := rk.Defaults.Harness; h != "" {
		if _, ok := runtimekit.LookupAgent(r, h); !ok {
			fail("defaults.harness", fmt.Errorf("unknown harness %q", h))
		}
	}
	for name, ag := range rk.Agents {
		h := cmp.Or(ag.Harness, rk.Defaults.Harness)
		if h == "" || h == runtimekit.HarnessHuman {
			continue
		}
		exercised[core.DocKindAgent+"/"+h] = true
		if ag.Role != "" {
			if _, ok := rk.Roles[ag.Role]; !ok {
				fail("agent "+name, fmt.Errorf("unknown role %q", ag.Role))
			}
		}
		a, ok := runtimekit.LookupAgent(r, h)
		if !ok {
			fail("agent "+name, fmt.Errorf("unknown harness %q", h))
			continue
		}
		dir := t.TempDir()
		spec := runtimekit.AgentRunSpec{
			RunID: "doc-run", Node: name, Model: cmp.Or(rk.Models[ag.Model], ag.Model), Reasoning: ag.Reasoning,
			PromptText: "doc example", WorkDir: dir, SkillsDir: filepath.Join(dir, "skills"),
			ConfigDir: filepath.Join(dir, "config"), OutDir: filepath.Join(dir, "out"), Settings: ag.Settings,
		}
		if _, err := a.BuildCommand(spec); err != nil {
			fail("agent "+name+" BuildCommand", err)
		}
	}
	for name, cfg := range fc.Effects {
		adapter := cmp.Or(cfg.Adapter, name)
		exercised[core.DocKindEffectHandler+"/"+adapter] = true
		h, err := r.NewEffectHandler(adapter, cfg.Config)
		if err != nil {
			fail("effect "+name, err)
		}
		closeLater(t, h)
	}
	sinks, err := logs.Sinks(fc)
	if err != nil {
		fail("logs", err)
	}
	for _, l := range sinks {
		exercised[core.DocKindEffectHandler+"/"+l.Name] = true
		cfg := maps.Clone(l.Config)
		if p, ok := cfg["path"].(string); ok {
			cfg["path"] = filepath.Join(t.TempDir(), p)
		} else {
			cfg = map[string]any{"path": filepath.Join(t.TempDir(), "log")}
			maps.Copy(cfg, l.Config)
		}
		h, err := r.NewEffectHandler(l.Name, cfg)
		if err != nil {
			fail("log "+l.Name, err)
		}
		closeLater(t, h)
	}
	nc, err := notifications.Of(fc)
	if err != nil {
		fail("notifications", err)
	}
	if nc != nil {
		exercised[core.DocKindEffectHandler+"/notifications"] = true
		for key, cfg := range nc.Channels {
			adapter, _ := cfg["type"].(string)
			exercised[core.DocKindNotificationChannel+"/"+cmp.Or(adapter, key)] = true
		}
		// The handler builds every channel through its registered ChannelFactory, the same way the engine does.
		h, err := r.NewEffectHandler("notifications", map[string]any{"default_channel": nc.DefaultChannel, "channels": nc.Channels})
		if err != nil {
			fail("notifications", err)
		}
		closeLater(t, h)
	}
	observers, err := observerkit.Observers(fc)
	if err != nil {
		fail("observers", err)
	}
	for _, obs := range observers {
		adapter := obs.EffectiveAdapter()
		exercised[core.DocKindObserver+"/"+adapter] = true
		cfg := tempPath(t, obs.Config, "path")
		ob, err := r.NewObserver(obs.Name, adapter, cfg)
		if err != nil {
			fail("observer "+obs.Name, err)
		}
		if ob != nil {
			t.Cleanup(func() { _ = core.CloseObserver(t.Context(), ob) })
		}
	}
	evaluators, err := evalkit.Evaluators(def)
	if err != nil {
		fail("evaluators", err)
	}
	for name, evCfg := range evaluators {
		adapter := cmp.Or(evCfg.Adapter, name)
		exercised[core.DocKindEvaluator+"/"+adapter] = true
		ev, err := evalkit.Open(r, name, evCfg)
		if err != nil {
			fail("evaluator "+name, err)
		}
		closeLater(t, ev)
	}
	constructEventSources(t, r, label, def, exercised)
}

// constructEventSources builds every registered event source for def, once per declared surface, and
// records the sources the example actually drives.
func constructEventSources(t *testing.T, r *core.Registry, label string, def core.Definition, exercised map[string]bool) {
	t.Helper()
	extras := []map[string]any{nil}
	for _, s := range def.Factory.Surfaces {
		extra, _ := s.Config["extra"].(map[string]any)
		extras = append(extras, extra)
	}
	for _, name := range core.ListEventSources(r) {
		fn, _ := core.LookupEventSource(r, name)
		for _, extra := range extras {
			src, err := fn(def, extra)
			if err != nil {
				t.Errorf("%s: event source %s: %v", label, name, err)
			}
			if src != nil && (name == "github-vcs" || name == "exec") {
				exercised[core.DocKindEventSource+"/"+name] = true
			}
		}
	}
	if hooks, _ := triggerkit.Webhooks(def); len(hooks) > 0 {
		exercised[core.DocKindEventSource+"/webhook"] = true
	}
	for _, n := range def.Workflow.Nodes {
		keys, _ := triggerkit.OfNode(n)
		if keys.Schedule != "" {
			exercised[core.DocKindEventSource+"/cron"] = true
		}
		if keys.Webhook != "" {
			exercised[core.DocKindEventSource+"/webhook"] = true
		}
	}
}

func closeLater(t *testing.T, v any) {
	if c, ok := v.(io.Closer); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
}
