package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type pluginCategory struct {
	key  string // JSON key of `factory plugins --json`
	kind string // ProviderDoc kind; empty for the plugin list itself
	list func() []string
}

func (a *App) pluginCategories() []pluginCategory {
	return []pluginCategory{
		{"plugins", "", a.Reg.ListPlugins},
		{"trackers", core.DocKindTracker, a.Reg.ListTrackers},
		{"vcs", core.DocKindVCS, func() []string { return vcs.ListAdapters(a.Reg) }},
		{"surfaces", core.DocKindSurface, a.Reg.ListSurfaces},
		{"journals", core.DocKindJournal, a.Reg.ListJournals},
		{"executors", core.DocKindExecutor, func() []string { return runtimekit.ListExecutors(a.Reg) }},
		{"agents", core.DocKindAgent, func() []string { return runtimekit.ListAgents(a.Reg) }},
		{"effect_handlers", core.DocKindEffectHandler, a.Reg.ListEffectHandlers},
		{"observers", core.DocKindObserver, a.Reg.ListObservers},
		{"evaluators", core.DocKindEvaluator, func() []string { return core.ListSlot(a.Reg, evalkit.Slot) }},
		{"run_stats", core.DocKindRunStats, a.Reg.ListRunStats},
		{"notification_channels", core.DocKindNotificationChannel, func() []string { return notifications.ListChannels(a.Reg) }},
		{"event_sources", core.DocKindEventSource, func() []string { return core.ListEventSources(a.Reg) }},
	}
}

func isHelpArg(s string) bool {
	return s == "-h" || s == "--help" || s == "help"
}

// cmdPlugins: no args = index; <kind> = providers of a kind; <kind> <name> = full guide; core [topic] = core config guides.
func (a *App) cmdPlugins(args []string, jsonOut bool) error {
	rest := args[:0:0]
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			jsonOut = true
			continue
		}
		rest = append(rest, arg)
	}
	args = rest
	switch {
	case len(args) == 0:
		return a.pluginsIndex(jsonOut)
	case isHelpArg(args[0]):
		fmt.Fprintf(a.Stdout, "usage: factory plugins [--json] [<kind> [name] | core [topic]]\n\nkinds: %s\ncore topics: %s\n",
			strings.Join(core.DocKinds(), ", "), strings.Join(core.CoreTopicNames(), ", "))
		return nil
	case args[0] == "core":
		return a.pluginsCore(args[1:], jsonOut)
	case len(args) > 2:
		return &ExitError{Code: 2, Err: errors.New("usage: factory plugins [<kind> [name] | core [topic]]")}
	}
	kind, err := core.NormalizeDocKind(args[0])
	if err != nil {
		return &ExitError{Code: 2, Err: fmt.Errorf("%w, or core", err)}
	}
	if len(args) == 1 {
		docs := a.providerDocs(kind)
		if jsonOut {
			return writeJSON(a.Stdout, docs)
		}
		if len(docs) == 0 {
			fmt.Fprintf(a.Stdout, "no %s providers registered\n", kind)
		}
		for _, d := range docs {
			a.printDocHeader(d)
		}
		return nil
	}
	doc, ok := a.providerDoc(kind, args[1])
	if !ok {
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown %s %q (registered: %s)", kind, args[1], strings.Join(a.kindNames(kind), ", "))}
	}
	if jsonOut {
		return writeJSON(a.Stdout, doc)
	}
	a.printDocHeader(doc)
	if strings.TrimSpace(doc.Doc) == "" {
		fmt.Fprintf(a.Stdout, "\n(no config guide registered for %s %s)\n", kind, doc.Name)
		return nil
	}
	fmt.Fprintf(a.Stdout, "\n%s\n", strings.TrimRight(doc.Doc, "\n"))
	return nil
}

type docSummary struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	ConfigPath string `json:"config_path"`
}

func (a *App) pluginsIndex(jsonOut bool) error {
	cats := a.pluginCategories()
	if jsonOut {
		info := map[string]any{}
		for _, c := range cats {
			info[c.key] = c.list()
		}
		docs := []docSummary{}
		for _, d := range core.ListProviderDocs(a.Reg, "") {
			if !slices.Contains(a.kindNames(d.Kind), d.Name) {
				continue // doc without a registered provider
			}
			docs = append(docs, docSummary{d.Kind, d.Name, d.Summary, d.ConfigPath})
		}
		info["docs"] = docs
		info["core_topics"] = core.CoreTopicNames()
		return writeJSON(a.Stdout, info)
	}
	for _, c := range cats {
		names := c.list()
		summaries := map[string]string{}
		for _, n := range names {
			if d, ok := core.LookupProviderDoc(a.Reg, c.kind, n); ok && d.Summary != "" {
				summaries[n] = d.Summary
			}
		}
		if len(summaries) == 0 { // one line, as before docs existed
			list := strings.Join(names, ", ")
			if list == "" {
				list = "(none)"
			}
			fmt.Fprintf(a.Stdout, "%-22s %s\n", c.key+":", list)
			continue
		}
		fmt.Fprintf(a.Stdout, "%s:\n", c.key)
		width := 0
		for _, n := range names {
			width = max(width, len(n))
		}
		for _, n := range names {
			fmt.Fprintln(a.Stdout, strings.TrimRight(fmt.Sprintf("  %-*s  %s", width, n, summaries[n]), " "))
		}
	}
	fmt.Fprintf(a.Stdout, "\nMore: factory plugins <kind> [name]   (kinds: %s)\n", strings.Join(core.DocKinds(), ", "))
	fmt.Fprintf(a.Stdout, "      factory plugins core <%s>\n", strings.Join(core.CoreTopicNames(), "|"))
	return nil
}

func (a *App) kindLister(kind string) func() []string {
	for _, c := range a.pluginCategories() {
		if c.kind == kind {
			return c.list
		}
	}
	return func() []string { return nil }
}

// kindNames lists the registered providers of kind; a doc alone does not make a provider available.
func (a *App) kindNames(kind string) []string {
	names := a.kindLister(kind)()
	sort.Strings(names)
	return names
}

func (a *App) providerDocs(kind string) []core.ProviderDoc {
	out := []core.ProviderDoc{}
	for _, n := range a.kindNames(kind) {
		if d, ok := a.providerDoc(kind, n); ok {
			out = append(out, d)
		}
	}
	return out
}

// providerDoc returns the described doc of a registered provider, or a bare entry when it registered none.
func (a *App) providerDoc(kind, name string) (core.ProviderDoc, bool) {
	if !slices.Contains(a.kindNames(kind), name) {
		return core.ProviderDoc{}, false
	}
	if doc, ok := core.DescribeProviderDoc(a.Reg, kind, name); ok {
		return doc, true
	}
	return core.ProviderDoc{Kind: kind, Name: name}, true
}

func (a *App) printDocHeader(d core.ProviderDoc) {
	if d.Summary != "" {
		fmt.Fprintf(a.Stdout, "%s  %s\n", d.Name, d.Summary)
	} else {
		fmt.Fprintf(a.Stdout, "%s (%s)\n", d.Name, d.Kind)
	}
	if d.ConfigPath != "" {
		fmt.Fprintf(a.Stdout, "  config: %s\n", d.ConfigPath)
	}
	keys := slices.Sorted(maps.Keys(d.Caps))
	for _, k := range keys {
		v := d.Caps[k]
		if list, ok := v.([]string); ok {
			v = strings.Join(list, ", ")
		}
		fmt.Fprintf(a.Stdout, "  %s: %v\n", k, v)
	}
}

func (a *App) pluginsCore(args []string, jsonOut bool) error {
	if len(args) > 1 {
		return &ExitError{Code: 2, Err: fmt.Errorf("usage: factory plugins core [%s]", strings.Join(core.CoreTopicNames(), "|"))}
	}
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintf(a.Stdout, "usage: factory plugins core [--json] [%s]\n", strings.Join(core.CoreTopicNames(), "|"))
		return nil
	}
	if len(args) == 0 {
		if jsonOut {
			return writeJSON(a.Stdout, map[string]any{"topics": core.CoreTopics()})
		}
		for _, t := range core.CoreTopics() {
			fmt.Fprintf(a.Stdout, "%-9s %s\n", t.Topic, t.Summary)
		}
		fmt.Fprintln(a.Stdout, "\nMore: factory plugins core <topic>")
		return nil
	}
	t, ok := core.DescribeCoreTopic(a.Reg, args[0])
	if !ok {
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown core topic %q (valid: %s)", args[0], strings.Join(core.CoreTopicNames(), ", "))}
	}
	if jsonOut {
		return writeJSON(a.Stdout, t)
	}
	fmt.Fprintln(a.Stdout, strings.TrimRight(t.Doc, "\n"))
	return nil
}
