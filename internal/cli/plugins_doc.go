package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

// airTriggerMapperSlot mirrors air.TriggerMapperSlot without importing the surface package.
const airTriggerMapperSlot = "air.trigger.mapper"

type pluginCategory struct {
	key  string // JSON key of `factory plugins --json`
	kind string // ProviderDoc kind; empty for the plugin list itself
	list func() []string
}

func (a *App) pluginCategories() []pluginCategory {
	return []pluginCategory{
		{"plugins", "", a.Reg.ListPlugins},
		{"trackers", core.DocKindTracker, a.Reg.ListTrackers},
		{"vcs", core.DocKindVCS, a.Reg.ListVCS},
		{"surfaces", core.DocKindSurface, a.Reg.ListSurfaces},
		{"journals", core.DocKindJournal, a.Reg.ListJournals},
		{"executors", core.DocKindExecutor, a.Reg.ListExecutors},
		{"agents", core.DocKindAgent, a.Reg.ListAgents},
		{"effect_handlers", core.DocKindEffectHandler, a.Reg.ListEffectHandlers},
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
			strings.Join(core.DocKinds, ", "), strings.Join(coreTopicNames(), ", "))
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
			docs = append(docs, docSummary{d.Kind, d.Name, d.Summary, d.ConfigPath})
		}
		info["docs"] = docs
		info["core_topics"] = coreTopicNames()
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
	fmt.Fprintf(a.Stdout, "\nMore: factory plugins <kind> [name]   (kinds: %s)\n", strings.Join(core.DocKinds, ", "))
	fmt.Fprintf(a.Stdout, "      factory plugins core <%s>\n", strings.Join(coreTopicNames(), "|"))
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

// kindNames merges registered providers of kind with providers that only registered a doc.
func (a *App) kindNames(kind string) []string {
	names := a.kindLister(kind)()
	for _, d := range core.ListProviderDocs(a.Reg, kind) {
		if !slices.Contains(names, d.Name) {
			names = append(names, d.Name)
		}
	}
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

// providerDoc returns the registered doc (or a bare fallback for a registered provider without one) with live caps.
func (a *App) providerDoc(kind, name string) (core.ProviderDoc, bool) {
	doc, hasDoc := core.LookupProviderDoc(a.Reg, kind, name)
	if !hasDoc {
		if !slices.Contains(a.kindLister(kind)(), name) {
			return core.ProviderDoc{}, false
		}
		doc = core.ProviderDoc{Kind: kind, Name: name}
	}
	doc.Caps = a.liveCaps(kind, name, doc.Caps)
	return doc, true
}

// liveCaps adds what a zero-config instance reports; providers that need config to construct keep their static caps.
func (a *App) liveCaps(kind, name string, static map[string]any) map[string]any {
	caps := maps.Clone(static)
	set := func(k string, v any) {
		if caps == nil {
			caps = map[string]any{}
		}
		caps[k] = v
	}
	switch kind {
	case core.DocKindSurface:
		if a.Reg.HasSurface(name) {
			if s, err := a.Reg.NewSurface(name, core.SurfaceConfig{Type: name}); err == nil {
				set("effects", s.SupportedEffects())
			}
		}
		if name == "air" {
			if m := core.ListSlot(a.Reg, airTriggerMapperSlot); len(m) > 0 {
				set("trigger_mappers", m)
			}
		}
	case core.DocKindExecutor:
		if a.Reg.HasExecutor(name) {
			if e, err := a.Reg.NewExecutor(name, core.ExecutorConfig{Type: name}); err == nil {
				c := e.Caps()
				set("isolation", c.Isolation)
				set("network_policy", c.NetworkPolicy)
				set("read_only_mount", c.ReadOnlyMount)
			}
		}
	}
	return caps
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

type coreTopic struct {
	Topic   string `json:"topic"`
	Summary string `json:"summary"`
	Doc     string `json:"doc,omitempty"`
}

var coreTopics = []coreTopic{
	{Topic: "factory", Summary: "factory.yaml: trackers, vcs, roles, agents, environments, surfaces, executors, logs, effects"},
	{Topic: "workflow", Summary: "workflow.yaml: stages, settings.limits, nodes, outcomes, output modes, rules, CEL variables"},
	{Topic: "effects", Summary: "standard effect kinds with their default target and args"},
	{Topic: "events", Summary: "core event kinds plus registered event sources and Air trigger mappers"},
}

func coreTopicNames() []string {
	out := make([]string, len(coreTopics))
	for i, t := range coreTopics {
		out[i] = t.Topic
	}
	return out
}

func (a *App) pluginsCore(args []string, jsonOut bool) error {
	if len(args) > 1 {
		return &ExitError{Code: 2, Err: fmt.Errorf("usage: factory plugins core [%s]", strings.Join(coreTopicNames(), "|"))}
	}
	if len(args) == 1 && isHelpArg(args[0]) {
		fmt.Fprintf(a.Stdout, "usage: factory plugins core [--json] [%s]\n", strings.Join(coreTopicNames(), "|"))
		return nil
	}
	if len(args) == 0 {
		if jsonOut {
			return writeJSON(a.Stdout, map[string]any{"topics": coreTopics})
		}
		for _, t := range coreTopics {
			fmt.Fprintf(a.Stdout, "%-9s %s\n", t.Topic, t.Summary)
		}
		fmt.Fprintln(a.Stdout, "\nMore: factory plugins core <topic>")
		return nil
	}
	idx := slices.IndexFunc(coreTopics, func(t coreTopic) bool { return t.Topic == args[0] })
	if idx < 0 {
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown core topic %q (valid: %s)", args[0], strings.Join(coreTopicNames(), ", "))}
	}
	t := coreTopics[idx]
	switch t.Topic {
	case "factory":
		t.Doc = fence(factoryGuide)
	case "workflow":
		t.Doc = fence(workflowGuide)
	case "effects":
		t.Doc = effectsGuide()
	case "events":
		t.Doc = a.eventsGuide()
	}
	if jsonOut {
		return writeJSON(a.Stdout, t)
	}
	fmt.Fprintln(a.Stdout, strings.TrimRight(t.Doc, "\n"))
	return nil
}

// fence turns ~~~ into ``` so guides can live in raw string literals.
func fence(s string) string { return strings.ReplaceAll(s, "~~~", "```") }

const factoryGuide = `# factory.yaml

Top-level keys (core.FactoryConfig). Provider-specific keys: factory plugins <kind> <name>.

- name: factory name (required); used for state dirs and surface objects.
- engine: optional engine version pin.
- owner: person or team that owns the factory.
- surface: default surface instance name (a key of surfaces); "local" when empty.
- trackers: map name -> {adapter, url, project, repo, path, token_env, label_prefix, done_state,
  state_mirror, state_rules, scoped_prefixes, extra}. adapter picks the tracker plugin.
- vcs: map name -> {adapter, url, token_env, base_dir, extra}. adapter picks the VCS plugin.
- models: map alias -> concrete model id; agents and defaults may use an alias.
- defaults: {model, harness, env, mcps, skills, tools, settings} inherited by every role and agent.
- skills: map name -> {source, path, sha256}; local path or pinned external source.
- mcps: map name -> {air: {connector}, local: {command, args, env, url, headers}, read_only}.
- tools: map name -> {uv, npm, bin: [{name, version, url, member, sha256}], script, docker_layer}.
- roles: map name -> {description, prompt, skills, mcps, tools, env, settings}.
- agents: map name -> {role, model, harness, reasoning, settings}; harness "human" never auto-starts.
- environments: map name -> {tracker, vcs, scope, repos: [{name, url, branch, write}], roles,
  ci: {mode, workflow, checks}, tools, network: {mode, allow}, vm, setup, settings}.
  At most one repo has write: true.
- surfaces: map name -> {type, executor, harness, max_parallel, poll_interval, worktree_root,
  project_id, journal, extra}. type picks the surface plugin.
- executors: map name -> {type, image, dockerfile, sbx_version, cpus, memory, timeout, secrets,
  env, auth_files, network}. type picks the executor plugin.
- notifications: {default_channel, channels: map name -> channel config}.
- logs: list of log sinks, either a name ("jsonl") or {name: jsonl, <config keys>}.
- effects: map handler name -> {adapter, <config keys>} for custom effect handlers.
- webhooks: map name -> {description, api_key_env, path}; nodes start on them with webhook: <name>.
- targets: free-form per-target maps for surface-specific overrides.

~~~yaml factory
name: demo
owner: platform-team
surface: local
trackers:
  tasks:
    adapter: markdown
    path: tasks
vcs:
  git:
    adapter: local-git
models:
  smart: claude-sonnet
defaults:
  model: smart
  harness: claude
roles:
  developer:
    prompt: roles/developer.md
agents:
  developer:
    role: developer
environments:
  main:
    tracker: tasks
    vcs: git
    repos:
      - name: app
        url: .
        write: true
surfaces:
  local:
    type: local
    executor: host
executors:
  host:
    type: worktree
logs: [jsonl]
~~~
`

const workflowGuide = `# workflow.yaml

Top-level keys (core.WorkflowConfig); compiled by core.Compile into flat rules.

## stages
Every stage a task can be in must be declared exactly once:
- final: list of terminal stages.
- waiting: map stage -> {wait: CEL}; the wait condition decides when the task leaves the stage.
- working: map stage -> {node, timeout, evidence, next_on_evidence}; node owns the stage, timeout
  (Go duration, required) bounds a run, evidence is an optional CEL that moves the task to
  next_on_evidence.

## settings
- environments: default environments for nodes that name none.
- limits: {agent_runs_per_ticket, fix_rounds, run_timeout_minutes, stale_hours, prompt_lines}.
- extra: free-form settings.

## nodes
Map name -> agent node:
- agent: a key of factory.yaml agents (required).
- environment / environments: where the node runs; else settings.environments, else all.
- on: event kinds that start it; schedule (+ timezone) adds schedule.tick; webhook: <name>
  starts it on that webhook; after: [node] starts it when those nodes finish.
- filters, when: extra start conditions; when is CEL.
- output: read-only | create-pr | push-to-source | push-to-new-branch | as-instructed
  (+ output_description, results_branch_prefix). create-pr needs the environment's branch_pattern.
- min_isolation: host | container | microvm; checked against the surface executor caps.
- settings: node settings merged over environment settings.
- outcomes: map outcome -> {if: CEL, else: <other outcome>, do: [effects]}. The agent reports
  the outcome; if picks between this outcome's do and the else outcome's do.

## rules
Flat rules: {id, environments, on: [event kinds], when: CEL, do: [effects]}.
Effects use the concise form "- stage.set: review" or "- review.put: {verdict: approve}";
"target:" (or "on:") overrides the target (task, pr, repo, env). Effect args may reference
facts with $task.id, $task.title, $task.stage, $pr.head, $pr.branch, $pr.repo, $env.name, ...
List them all with: factory plugins core effects.

## CEL variables
- task: id, tracker, title, stage, state, labels, fields, assignee, blockers_closed,
  children_closed, last_human_comment_after_bot, stage_attempts, closed.
- pr: null without a PR, else number, repo, branch, head, base, author, ci, approved_at_head,
  changes_requested_at_head, product_changed, conflicting, behind, merged, external_review_wait_expired.
- run: active_run_id, node, outcome, fix_rounds, agent_runs, size_estimate.
- env: name, write_repo, ci_mode, main_red.
- event: kind, key, environment and the event data (node, outcome, run_id, launch_stage, webhook, ...).
- extras, labels, stage_age_minutes, helper hasLabel("name").
settings.limits values are not CEL variables; write the number in the expression
(for example run.fix_rounds < 3).

~~~yaml workflow
stages:
  final: [done]
  waiting:
    todo:
      wait: "true"
    review:
      wait: pr != null && pr.merged
  working:
    implementing:
      node: implement
      timeout: 2h
settings:
  environments: [main]
  limits:
    fix_rounds: 3
nodes:
  implement:
    agent: developer
    on: [stage.changed]
    when: task.stage == "implementing"
    output: create-pr
    outcomes:
      done:
        do:
          - stage.set: review
      blocked:
        do:
          - blocker.park: {title: Needs input, reason: "see run log"}
          - stage.set: todo
rules:
  - id: merged-to-done
    on: [pr.merged]
    do:
      - stage.set: done
~~~
`

var effectDocs = []struct{ kind, target, args string }{
	{core.EffectStageSet, "task", "value: stage (- stage.set: review)"},
	{core.EffectLabelSet, "task", "value: label; a scoped prefix (risk:) replaces its sibling"},
	{core.EffectLabelUnset, "task", "value: label"},
	{core.EffectFieldSet, "task", "name, value or from, optional sizes map"},
	{core.EffectCommentPut, "task", "body"},
	{core.EffectCommentUpsert, "task", "slot, body (rewrites the comment with that slot)"},
	{core.EffectAssign, "task", "value: assignee"},
	{core.EffectIssueCreate, "task", "title, body, repo, labels, fields; or children: [{title, ...}]"},
	{core.EffectLessonRecord, "task", "text (or value), scope, target, evidence; or lesson: {...}"},
	{core.EffectBlockerPark, "task", "title, body or reason"},
	{core.EffectPROpen, "pr", "title, body, base, draft"},
	{core.EffectReviewPut, "pr", "verdict (approve|request_changes|comment), focus, body; expect: {head: $pr.head}"},
	{core.EffectPRRequestReviewers, "pr", "reviewers: list"},
	{core.EffectPRMirrorStage, "pr", "value: stage to mirror on the PR"},
	{core.EffectBranchUpdate, "pr", "base; expect: {head: $pr.head}"},
	{core.EffectMerge, "pr", "expect: {head: $pr.head}"},
	{core.EffectRunStart, "env", "node (the surface adds run_id and output)"},
	{core.EffectRunCancel, "env", "run_id, else node (or value), else every run of the task"},
	{core.EffectNotify, "task", "channel, recipient, title, text (routed to notifications.channels)"},
	{core.EffectLogPut, "task", "free-form fields written to each logs: sink"},
}

func effectsGuide() string {
	var b strings.Builder
	b.WriteString("# Effects\n\nUsed in rules[].do and nodes.*.outcomes.*.do. \"target:\" overrides the default target.\n\n")
	b.WriteString("| kind | default target | args |\n|---|---|---|\n")
	for _, e := range effectDocs {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", e.kind, e.target, e.args)
	}
	return b.String()
}

var eventDocs = []struct{ kind, desc string }{
	{core.EventStageChanged, "task moved to another stage"},
	{core.EventLabelAdded, "label added to a task"},
	{core.EventPROpened, "pull request opened"},
	{core.EventPRPush, "new commits pushed to the PR branch"},
	{core.EventPRReviewed, "review submitted on the PR"},
	{core.EventPRMerged, "PR merged"},
	{core.EventCIUpdated, "CI status changed"},
	{core.EventRunFinished, "agent run finished (data: node, outcome, run_id, launch_stage)"},
	{core.EventRunLost, "agent run disappeared without an outcome"},
	{core.EventScheduleTick, "cron tick for nodes with schedule:"},
	{core.EventWebhook, "inbound webhook (data: webhook)"},
	{core.EventTicketClosed, "task closed in the tracker"},
	{core.EventHumanComment, "a person commented"},
	{core.EventManual, "manual trigger (factory run / tick)"},
}

func (a *App) eventsGuide() string {
	var b strings.Builder
	b.WriteString("# Events\n\nEvent kinds for rules[].on and nodes.*.on. Events only wake the engine; facts are re-read.\n\n")
	for _, e := range eventDocs {
		fmt.Fprintf(&b, "- %s: %s\n", e.kind, e.desc)
	}
	list := func(names []string) string {
		if len(names) == 0 {
			return "(none)"
		}
		return strings.Join(names, ", ")
	}
	fmt.Fprintf(&b, "\nRegistered event sources: %s\n", list(core.ListEventSources(a.Reg)))
	fmt.Fprintf(&b, "Registered Air trigger mappers: %s\n", list(core.ListSlot(a.Reg, airTriggerMapperSlot)))
	return b.String()
}
