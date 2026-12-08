package core

import (
	"fmt"
	"strings"
)

// CoreTopic is one engine-level config guide shown by `factory plugins core <topic>`.
type CoreTopic struct {
	Topic   string `json:"topic"`
	Summary string `json:"summary"`
	Doc     string `json:"doc,omitempty"`
}

var coreTopics = []CoreTopic{
	{Topic: "factory", Summary: "factory.yaml: trackers, vcs, roles, agents, environments, surfaces, executors, logs, effects"},
	{Topic: "workflow", Summary: "workflow.yaml: stages, settings.limits, nodes, outcomes, output modes, rules, CEL variables"},
	{Topic: "effects", Summary: "standard effect kinds with their default target and args"},
	{Topic: "events", Summary: "core event kinds plus registered event sources"},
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

// DescribeCoreTopic returns topic with its guide; the events guide lists the event sources registered in r.
func DescribeCoreTopic(r *Registry, topic string) (CoreTopic, bool) {
	for _, t := range coreTopics {
		if t.Topic != topic {
			continue
		}
		switch topic {
		case "factory":
			t.Doc = fence(factoryGuide)
		case "workflow":
			t.Doc = fence(workflowGuide)
		case "effects":
			t.Doc = effectsGuide()
		case "events":
			t.Doc = eventsGuide(r)
		}
		return t, true
	}
	return CoreTopic{}, false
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
- extras: free-form facts from the surface.
- labels: the task labels (list of strings).
- stage_age_minutes: minutes since the task entered its stage.
- hasLabel("name"): true when the task has that exact label.
- hasPrefix("prefix:"): true when a task label starts with that prefix (for example hasPrefix("risk:")).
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

var effectDocs = []struct{ kind, args string }{
	{EffectStageSet, "value: stage (- stage.set: review)"},
	{EffectLabelSet, "value: label; a scoped prefix (risk:) replaces its sibling"},
	{EffectLabelUnset, "value: label"},
	{EffectFieldSet, "name, value or from, optional sizes map"},
	{EffectCommentPut, "body"},
	{EffectCommentUpsert, "slot, body (rewrites the comment with that slot)"},
	{EffectAssign, "value: assignee"},
	{EffectIssueCreate, "title, body, repo, labels, fields; or children: [{title, ...}]"},
	{EffectLessonRecord, "text (or value), scope, target, evidence; or lesson: {...}"},
	{EffectBlockerPark, "title, body or reason"},
	{EffectPROpen, "title, body, base, draft"},
	{EffectReviewPut, "verdict (approve|request_changes|comment), focus, body; expect: {head: $pr.head}"},
	{EffectPRRequestReviewers, "reviewers: list"},
	{EffectPRMirrorStage, "value: stage to mirror on the PR"},
	{EffectBranchUpdate, "base; expect: {head: $pr.head}"},
	{EffectMerge, "expect: {head: $pr.head}"},
	{EffectRunStart, "node (the surface adds run_id and output)"},
	{EffectRunCancel, "run_id, else node (or value), else every run of the task"},
	{EffectNotify, "channel, recipient, title, text (routed to notifications.channels)"},
	{EffectLogPut, "free-form fields written to each logs: sink"},
}

// defaultTarget is the target kind the engine picks for an effect without "target:".
func defaultTarget(kind string) string {
	return resolveTarget(CompiledEffect{Kind: kind}, Facts{}, Event{}).Kind
}

func effectsGuide() string {
	var b strings.Builder
	b.WriteString("# Effects\n\nUsed in rules[].do and nodes.*.outcomes.*.do. \"target:\" overrides the default target.\n\n")
	b.WriteString("| kind | default target | args |\n|---|---|---|\n")
	for _, e := range effectDocs {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", e.kind, defaultTarget(e.kind), e.args)
	}
	return b.String()
}

var eventDocs = []struct{ kind, desc string }{
	{EventStageChanged, "task moved to another stage"},
	{EventLabelAdded, "label added to a task"},
	{EventPROpened, "pull request opened"},
	{EventPRPush, "new commits pushed to the PR branch"},
	{EventPRReviewed, "review submitted on the PR"},
	{EventPRMerged, "PR merged"},
	{EventCIUpdated, "CI status changed"},
	{EventRunFinished, "agent run finished (data: node, outcome, run_id, launch_stage)"},
	{EventRunLost, "agent run disappeared without an outcome"},
	{EventScheduleTick, "cron tick for nodes with schedule:"},
	{EventWebhook, "inbound webhook (data: webhook)"},
	{EventTicketClosed, "task closed in the tracker"},
	{EventHumanComment, "a person commented"},
	{EventManual, "manual trigger (factory run / tick)"},
}

func eventsGuide(r *Registry) string {
	var b strings.Builder
	b.WriteString("# Events\n\nEvent kinds for rules[].on and nodes.*.on. Events only wake the engine; facts are re-read.\n\n")
	for _, e := range eventDocs {
		fmt.Fprintf(&b, "- %s: %s\n", e.kind, e.desc)
	}
	sources := "(none)"
	if r != nil {
		if names := ListEventSources(r); len(names) > 0 {
			sources = strings.Join(names, ", ")
		}
	}
	fmt.Fprintf(&b, "\nRegistered event sources: %s\n", sources)
	return b.String()
}
