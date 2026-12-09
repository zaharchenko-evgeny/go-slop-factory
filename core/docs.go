package core

import (
	"fmt"
	"maps"
	"sort"
	"strings"
)

// ProviderDocSlot is the Registry slot holding ProviderDoc entries keyed by "<kind>/<name>".
const ProviderDocSlot = "plugin.doc"

// Canonical ProviderDoc kinds, one per pluggable provider category.
const (
	DocKindTracker             = "tracker"
	DocKindVCS                 = "vcs"
	DocKindSurface             = "surface"
	DocKindExecutor            = "executor"
	DocKindAgent               = "agent"
	DocKindJournal             = "journal"
	DocKindEffectHandler       = "effect_handler"
	DocKindObserver            = "observer"
	DocKindEvaluator           = "evaluator"
	DocKindRunStats            = "run_stats"
	DocKindNotificationChannel = "notification_channel"
	DocKindEventSource         = "event_source"
)

// ProviderDoc is a plugin's own config guide: a one-line summary, where it lives in
// factory.yaml, optional capabilities, and a Markdown body with examples.
type ProviderDoc struct {
	Kind       string         `json:"kind"`
	Name       string         `json:"name"`
	Summary    string         `json:"summary"`
	ConfigPath string         `json:"config_path"`
	Caps       map[string]any `json:"caps,omitempty"`
	Doc        string         `json:"doc"`
	// CapsFunc adds capabilities that depend on what else is registered; DescribeProviderDoc merges them into Caps.
	CapsFunc func(*Registry) map[string]any `json:"-"`
}

// CapsMap renders executor Caps as ProviderDoc caps.
func CapsMap(c Caps) map[string]any {
	caps := map[string]any{"isolation": c.Isolation, "network_policy": c.NetworkPolicy, "read_only_mount": c.ReadOnlyMount}
	if c.RestoreWorkspace {
		caps["restore_workspace"] = true
	}
	return caps
}

// DescribeProviderDoc returns the doc for kind and name with CapsFunc merged into a copy of Caps
// and CapsFunc cleared; the stored doc is not changed.
func DescribeProviderDoc(r *Registry, kind, name string) (ProviderDoc, bool) {
	doc, ok := LookupProviderDoc(r, kind, name)
	if !ok {
		return ProviderDoc{}, false
	}
	doc.Caps = maps.Clone(doc.Caps)
	if doc.CapsFunc != nil {
		if extra := doc.CapsFunc(r); len(extra) > 0 {
			if doc.Caps == nil {
				doc.Caps = map[string]any{}
			}
			maps.Copy(doc.Caps, extra)
		}
	}
	doc.CapsFunc = nil
	return doc, true
}

// RegisterProviderDoc stores doc in r under "<kind>/<name>"; it ignores a nil registry or empty kind/name.
func RegisterProviderDoc(r *Registry, doc ProviderDoc) {
	if r == nil || doc.Kind == "" || doc.Name == "" {
		return
	}
	ProvideSlot(r, ProviderDocSlot, doc.Kind+"/"+doc.Name, doc)
}

// LookupProviderDoc returns the doc registered for kind and name.
func LookupProviderDoc(r *Registry, kind, name string) (ProviderDoc, bool) {
	if r == nil {
		return ProviderDoc{}, false
	}
	return LookupSlot[ProviderDoc](r, ProviderDocSlot, kind+"/"+name)
}

// ListProviderDocs returns registered docs sorted by kind then name, filtered by kind when non-empty.
func ListProviderDocs(r *Registry, kind string) []ProviderDoc {
	if r == nil {
		return nil
	}
	var out []ProviderDoc
	for _, key := range ListSlot(r, ProviderDocSlot) {
		doc, ok := LookupSlot[ProviderDoc](r, ProviderDocSlot, key)
		if !ok || (kind != "" && doc.Kind != kind) {
			continue
		}
		out = append(out, doc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

var docKindAliases = map[string]string{
	"tracker": DocKindTracker, "trackers": DocKindTracker,
	"vcs":     DocKindVCS,
	"surface": DocKindSurface, "surfaces": DocKindSurface,
	"executor": DocKindExecutor, "executors": DocKindExecutor,
	"agent": DocKindAgent, "agents": DocKindAgent,
	"journal": DocKindJournal, "journals": DocKindJournal,
	"effect_handler": DocKindEffectHandler, "effect_handlers": DocKindEffectHandler,
	"effect": DocKindEffectHandler, "effects": DocKindEffectHandler,
	"observer": DocKindObserver, "observers": DocKindObserver,
	"evaluator": DocKindEvaluator, "evaluators": DocKindEvaluator,
	"eval": DocKindEvaluator, "evals": DocKindEvaluator,
	"run_stats": DocKindRunStats, "run_stat": DocKindRunStats, "stats": DocKindRunStats,
	"notification_channel": DocKindNotificationChannel, "notification_channels": DocKindNotificationChannel,
	"channel": DocKindNotificationChannel, "channels": DocKindNotificationChannel,
	"event_source": DocKindEventSource, "event_sources": DocKindEventSource,
	"trigger": DocKindEventSource, "triggers": DocKindEventSource,
}

var docKinds = [...]string{
	DocKindTracker, DocKindVCS, DocKindSurface, DocKindJournal, DocKindExecutor,
	DocKindAgent, DocKindEffectHandler, DocKindObserver, DocKindEvaluator, DocKindRunStats,
	DocKindNotificationChannel, DocKindEventSource,
}

// DocKinds returns the canonical ProviderDoc kinds in display order.
func DocKinds() []string { return append([]string(nil), docKinds[:]...) }

// NormalizeDocKind maps singular/plural and hyphen/underscore spellings to a canonical kind.
func NormalizeDocKind(raw string) (string, error) {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "-", "_")
	if k, ok := docKindAliases[key]; ok {
		return k, nil
	}
	return "", fmt.Errorf("unknown kind %q (valid: %s)", raw, strings.Join(docKinds[:], ", "))
}

// ExtractFencedYAML returns the bodies of every fenced block opened by "```yaml <tag>" and closed by "```".
// An unterminated block is dropped.
func ExtractFencedYAML(md, tag string) []string {
	want := []string{"```yaml"}
	if tag != "" {
		want = append(want, tag)
	}
	var out []string
	var body []string
	in := false
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !in {
			f := strings.Fields(trimmed)
			if len(f) == len(want) && f[0] == want[0] && (len(f) == 1 || f[1] == want[1]) {
				in, body = true, nil
			}
			continue
		}
		if trimmed == "```" {
			out = append(out, strings.Join(body, "\n")+"\n")
			in = false
			continue
		}
		body = append(body, line)
	}
	return out
}
