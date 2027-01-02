package core

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"cel.dev/cel-go/cel"
)

// CoreTopic is one engine-level config guide shown by `factory plugins core <topic>`.
type CoreTopic struct {
	Topic   string `json:"topic"`
	Summary string `json:"summary"`
	Doc     string `json:"doc,omitempty"`
}

var coreTopics = []CoreTopic{
	{Topic: "factory", Summary: "factory.yaml: trackers, environments, surfaces, effects, and plugin-claimed sections"},
	{Topic: "workflow", Summary: "workflow.yaml: stages, settings.limits, nodes, outcomes, output modes, rules, CEL variables"},
	{Topic: "effects", Summary: "engine effect kinds plus effect kinds registered by plugins"},
	{Topic: "events", Summary: "engine event kinds plus registered event sources"},
}

// CoreTopics lists the core topics with their summaries, without the guide bodies.
func CoreTopics() []CoreTopic { return append([]CoreTopic(nil), coreTopics...) }

// CoreTopicNames lists the core topic names in display order.
func CoreTopicNames() []string {
	out := make([]string, len(coreTopics))
	for i, t := range coreTopics {
		out[i] = t.Topic
	}
	return out
}

// DescribeCoreTopic returns topic with its guide. Each guide adds what plugins registered in r
// (claimed sections, fact namespaces, CEL names, effect specs, event sources); r may be nil.
func DescribeCoreTopic(r *Registry, topic string) (CoreTopic, bool) {
	for _, t := range coreTopics {
		if t.Topic != topic {
			continue
		}
		switch topic {
		case "factory":
			t.Doc = factoryGuide(r)
		case "workflow":
			t.Doc = workflowGuide(r)
		case "effects":
			t.Doc = effectsGuide(r)
		case "events":
			t.Doc = eventsGuide(r)
		}
		return t, true
	}
	return CoreTopic{}, false
}

// fence turns ~~~ into ``` so guides can live in raw string literals.
func fence(s string) string { return strings.ReplaceAll(s, "~~~", "```") }

const factoryGuideHead = `# factory.yaml

Top-level keys (core.FactoryConfig). Provider-specific keys: factory plugins <kind> <name>.
Every other top-level key must be claimed by a registered domain (Domain.Sections); an unclaimed
key fails Compile.

- name: factory name (required); used for state dirs and surface objects.
- description: short human-readable summary of what this factory handles; shown by registry list, overview, and describe.
- owner: person or team that owns the factory.
- surface: default surface instance name (a key of surfaces); "local" when empty.
- workflow: list of files that describe the process, [workflow.yaml] by default. The suffix picks the
  format: .yaml, .bpmn, .dmn, or one that a plugin adds.
- trackers: map name -> {adapter, <adapter config>}. adapter picks the tracker plugin; see
  factory plugins tracker <type> for each adapter's config keys.
- environments: map name -> {tracker, vcs, scope, repos: [{name, url, branch, write}], roles,
  tools, network: {mode, allow}, setup, settings, <plugin keys>}. At most one repo has write: true.
  Surface and domain plugins decode their own extra environment keys (factory plugins surface <type>).
- surfaces: map name -> {type, journal, run_stats, <surface config>}. type picks the surface
  plugin; journal picks the journal plugin and run_stats picks the run-stats provider (surface
  defaults when empty). The surface plugin reads the other keys: factory plugins surface <type>.
- effects: map handler name -> {adapter, kinds: [effect kinds], <config keys>} for custom effect
  handlers. kinds lists the effect kinds the handler serves so Compile accepts them and the engine
  routes them here.

`

const factoryGuideExample = `~~~yaml factory
name: demo
owner: platform-team
surface: local
trackers:
  tasks:
    adapter: my-tracker
    path: tasks
vcs:
  code:
    adapter: my-vcs
models:
  smart: model-a
defaults:
  model: smart
  harness: my-agent
roles:
  developer:
    prompt: roles/developer.md
agents:
  developer:
    role: developer
environments:
  main:
    tracker: tasks
    vcs: code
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
    type: my-executor
logs: [audit-log]
~~~
`

func factoryGuide(r *Registry) string {
	var b strings.Builder
	b.WriteString(factoryGuideHead)
	b.WriteString("## Plugin sections\n\n")
	b.WriteString("Top-level keys claimed by registered domains (Domain.Sections). See factory plugins for each provider's config keys.\n\n")
	type secEntry struct{ key, domain string }
	var secs []secEntry
	if r != nil {
		for _, d := range r.sortedDomains() {
			for _, s := range d.Sections {
				secs = append(secs, secEntry{s, d.Name})
			}
		}
	}
	if len(secs) == 0 {
		b.WriteString("(none registered)\n\n")
	} else {
		sort.Slice(secs, func(i, j int) bool { return secs[i].key < secs[j].key })
		for _, s := range secs {
			fmt.Fprintf(&b, "- %s: domain %s\n", s.key, s.domain)
		}
		b.WriteString("\n")
	}
	b.WriteString(factoryGuideExample)
	return fence(b.String())
}

const workflowGuideHead = `# workflow.yaml

Top-level keys (core.WorkflowConfig); compiled by core.Compile into flat rules.

## stages
Every stage a task can be in must be declared exactly once:
- final: list of terminal stages.
- waiting: map stage -> {wait: CEL}; the wait condition decides when the task leaves the stage.
- working: map stage -> {node, timeout, evidence, next_on_evidence, paused_when}; node owns the stage,
  timeout (Go duration, required) bounds a run, evidence is an optional CEL that moves the task to
  next_on_evidence, and while the optional CEL paused_when holds the timeout does not count.

## settings
- environments: default environments for nodes that name none.
- limits: {agent_runs_per_ticket, fix_rounds, fix_nodes, max_cost_usd_per_ticket, on_exceeded, run_timeout_minutes, prompt_lines}.
  List nodes counted by fix_rounds in fix_nodes. on_exceeded is an optional effect list with $extras.limit.kind and $extras.limit.reason available.
  Clear a spent window with factory task reset-limits (or factory task reply --reset-limits); run and spend history stays in the journal.
- extra: free-form settings.

## nodes
Map name -> agent node:
- agent: a key of factory.yaml agents (required).
- environment / environments: where the node runs; else settings.environments, else all.
- on: event kinds that start it; schedule (+ timezone) adds schedule.tick; webhook: <name>
  starts it on that webhook; after: [node] starts it when those nodes finish
  without moving the stage (not when they fail). It does not see which outcome they reported.
- filters, when: extra start conditions; when is CEL.
- output: read-only | create-pr | push-to-source | push-to-new-branch | as-instructed
  (+ results_branch_prefix). create-pr needs the environment's branch_pattern.
- min_isolation: host | container | microvm; checked against the surface executor caps.
- settings: node settings merged over environment settings.
- outcomes: map outcome -> {if: CEL, else: <other outcome>, do: [effects]}. The agent reports
  the outcome; if picks between this outcome's do and the else outcome's do.
- actions: map action -> {description, if: CEL, do: [effects]}. The agent calls factory do <action>
  while it works, as often as it needs; the effects apply at once and the run goes on. An action
  cannot move the task, start a run or cancel one: use an outcome.

## rules
Flat rules: {id, environments, on: [event kinds], when: CEL, do: [effects]}.
Effects use the concise form "- stage.set: review" or "- review.put: {verdict: approve}";
"target:" (or "on:") overrides the target (task, pr, repo, env). Effect args may reference
facts with $task.id, $task.title, $task.stage, $pr.head, $pr.branch, $pr.repo, $env.name, ...
List them all with: factory plugins core effects.

`

const workflowGuideExample = `~~~yaml workflow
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

// celCoreDocs documents the CEL names newCELEnv declares without a registry.
var celCoreDocs = []struct{ name, desc string }{
	{"task", "id, tracker, title, stage, fields, stage_attempts, closed, url, plus tracker data."},
	{"run", "active_run_id, node, outcome, note, fix_rounds, agent_runs, cost_usd."},
	{"env", "name, write_repo, plus surface data."},
	{"event", "kind, key, environment, node, outcome, action, launch_stage and the event data (webhook, ...)."},
	{"extras", "free-form facts from the surface."},
	{"stage_age_minutes", "minutes since the task entered its stage."},
}

func workflowGuide(r *Registry) string {
	var b strings.Builder
	b.WriteString(workflowGuideHead)
	b.WriteString("## CEL variables\n")
	for _, v := range celCoreDocs {
		fmt.Fprintf(&b, "- %s: %s\n", v.name, v.desc)
	}
	core := map[string]bool{}
	for _, v := range celCoreDocs {
		core[v.name] = true
	}
	var namespaces []string
	if r != nil {
		namespaces = r.factNamespaces()
		for _, ns := range namespaces {
			fmt.Fprintf(&b, "- %s: plugin fact namespace; null when its provider has no facts.\n", ns)
			core[ns] = true
		}
	}
	// Other names come from plugin CEL options; diff against the registry-free env to find them.
	if full, err := newCELEnv(r); err == nil && r != nil {
		base, _ := newCELEnv(nil)
		var vars, funcs []string
		for _, v := range full.Variables() {
			if !core[v.Name()] {
				vars = append(vars, v.Name())
			}
		}
		for name := range full.Functions() {
			if !base.HasFunction(name) {
				funcs = append(funcs, name)
			}
		}
		for _, m := range full.Macros() {
			if name := m.Function(); !slices.Contains(funcs, name) && !slices.ContainsFunc(base.Macros(), func(b cel.Macro) bool { return b.Function() == name }) {
				funcs = append(funcs, name)
			}
		}
		sort.Strings(vars)
		sort.Strings(funcs)
		for _, v := range vars {
			fmt.Fprintf(&b, "- %s: plugin variable.\n", v)
		}
		for _, f := range funcs {
			fmt.Fprintf(&b, "- %s(...): plugin function.\n", f)
		}
	}
	b.WriteString("settings.limits values are not CEL variables; write the number in the expression\n(for example run.fix_rounds < 3).\n\n")
	b.WriteString(workflowGuideExample)
	return fence(b.String())
}

// engineEffectDocs documents the effects the engine itself applies.
var engineEffectDocs = []struct{ kind, args string }{
	{EffectStageSet, "value: stage (- stage.set: review)"},
	{EffectRunStart, "node (the surface adds run_id and output)"},
	{EffectRunCancel, "run_id, else node (or value), else every run of the task"},
}

// defaultTarget is the target kind the engine picks for an effect without "target:".
func defaultTarget(specs map[string]EffectSpec, kind string) string {
	return resolveTarget(&CompiledWorkflow{EffectSpecs: specs}, CompiledEffect{Kind: kind}, Facts{}, Event{}).Kind
}

func effectsGuide(r *Registry) string {
	var specs map[string]EffectSpec
	var aliases map[string]string
	if r != nil {
		specs, aliases = r.effectSpecs(), r.preconditionAliases()
	}
	var b strings.Builder
	b.WriteString("# Effects\n\nUsed in rules[].do and nodes.*.outcomes.*.do and\nnodes.*.actions.*.do. \"target:\" overrides the default target.\n\n")
	b.WriteString("## Engine effects\n\n| kind | default target | args |\n|---|---|---|\n")
	for _, e := range engineEffectDocs {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", e.kind, defaultTarget(specs, e.kind), e.args)
	}
	b.WriteString("\n## Plugin effects\n\n")
	kinds := slices.Sorted(maps.Keys(specs))
	if len(kinds) == 0 {
		b.WriteString("(none registered)\n")
	} else {
		b.WriteString("Args: see the guide of the plugin that handles the kind (factory plugins <kind> <name>).\n\n")
		b.WriteString("| kind | default target | flags |\n|---|---|---|\n")
		for _, k := range kinds {
			var flags []string
			if specs[k].CommitLast {
				flags = append(flags, "commit-last")
			}
			if specs[k].Optional {
				flags = append(flags, "optional")
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", k, defaultTarget(specs, k), strings.Join(flags, ", "))
		}
		b.WriteString("\ncommit-last: applied after the other effects of the same decision. optional: a no-op when no handler is configured.\n")
	}
	if len(aliases) > 0 {
		b.WriteString("\n## Precondition aliases\n\nShort keys for expect: {<alias>: value}, checked against fresh facts before the effect applies.\n\n")
		for _, k := range slices.Sorted(maps.Keys(aliases)) {
			fmt.Fprintf(&b, "- %s: %s\n", k, aliases[k])
		}
	}
	return b.String()
}

var eventDocs = []struct{ kind, desc string }{
	{EventStageChanged, "task moved to another stage"},
	{EventRunFinished, "agent run finished (data: node, outcome, run_id, launch_stage; applied: the run applied its own outcome, so outcome is empty and only run.start effects follow; started_by: the event behind a run without a task)"},
	{EventRunAction, "a running agent called an action of its node (data: node, action, launch_stage)"},
	{EventRunLost, "agent run disappeared without an outcome"},
	{EventRunActive, "an agent of the task is still running; sent on every poll"},
	{EventScheduleTick, "cron tick for nodes with schedule:"},
	{EventManual, "manual trigger (factory run / tick)"},
}

func eventsGuide(r *Registry) string {
	var b strings.Builder
	b.WriteString("# Events\n\nEvent kinds for rules[].on and nodes.*.on. Events only wake the engine; facts are re-read.\n\n")
	b.WriteString("## Engine events\n\n")
	for _, e := range eventDocs {
		fmt.Fprintf(&b, "- %s: %s\n", e.kind, e.desc)
	}
	b.WriteString("\nPlugins emit domain kinds: label.added, pr.opened, pr.merged (see factory plugins tracker <name>\nand factory plugins vcs <name>) and webhook (data: webhook) from the webhook trigger.\n")
	sources := "(none)"
	if r != nil {
		if names := ListEventSources(r); len(names) > 0 {
			sources = strings.Join(names, ", ")
		}
	}
	fmt.Fprintf(&b, "\nRegistered event sources: %s\n", sources)
	return b.String()
}
