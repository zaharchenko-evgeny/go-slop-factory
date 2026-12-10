// Width-safe text helpers and the call/result renderers of the factory tools.

import type { ActiveLocalTask } from "./local-work.ts";
import type {
  CreatedTask,
  DeployItem,
  DeployPlan,
  DoctorReport,
  ExecTaskResult,
  FactoryStatus,
  FollowupResult,
  HandbackResult,
  Overview,
  OverviewFactory,
  PiUsage,
  ReplyResult,
  StageGroup,
  SubmitResult,
  TaskCard,
  TaskDetail,
  TaskFacts,
  TasksInfo,
  TickResult,
  TriggerResult,
} from "./types.ts";
import { extractFactoryCost, extractOverviewCost, formatCostUSD, formatUsageSummary } from "./usage.ts";

const ANSI_SGR = /\x1b\[[0-9;]*m/g;
const ANSI_RESET = "\x1b[0m";

/** Character count without ANSI color escapes. */
export function visibleLength(text: string): number {
  return Array.from(text.replace(ANSI_SGR, "")).length;
}

/** Clips to `width` visible characters with a trailing ellipsis; a reset follows when colors were cut. */
export function fitWidth(text: string, width: number): string {
  if (visibleLength(text) <= width) return text;
  if (width <= 0) return "";
  const limit = width - 1;
  const escape = /\x1b\[[0-9;]*m/y;
  let out = "";
  let count = 0;
  let colored = false;
  for (let i = 0; i < text.length && count < limit; ) {
    escape.lastIndex = i;
    const match = escape.exec(text);
    if (match) {
      out += match[0];
      colored = true;
      i += match[0].length;
      continue;
    }
    const char = String.fromCodePoint(text.codePointAt(i) ?? 0);
    out += char;
    i += char.length;
    count++;
  }
  return `${out}…${colored ? ANSI_RESET : ""}`;
}

/** A Pi TUI component that renders fixed lines, splitting embedded newlines and fitting each to the width. */
export function linesComponent(lines: string[]): { render(width: number): string[]; invalidate(): void } {
  const split = lines.flatMap((line) => line.split("\n"));
  return {
    render: (width: number) => split.map((line) => fitWidth(line, width)),
    invalidate() {},
  };
}

/** The part of Pi's theme the tool renderers use. */
export interface ToolTheme {
  fg(color: string, text: string): string;
  bold(text: string): string;
}

export interface ToolRenderOptions {
  expanded?: boolean;
  isPartial?: boolean;
}

export interface ToolRenderContext {
  isError?: boolean;
  keyHint?: (action: string, desc: string) => string;
}

export interface ToolResultLike {
  content?: { type: string; text?: string }[];
  details?: unknown;
  usage?: PiUsage;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function stringArg(args: Record<string, unknown>, key: string): string | undefined {
  const value = args[key];
  return typeof value === "string" && value !== "" ? value : undefined;
}

function callParams(toolName: string, args: Record<string, unknown>): string[] {
  const params: string[] = [];
  for (const key of ["ref", "webhook", "outcome", "name", "tracker", "surface", "template", "stage", "env", "mode", "url"]) {
    const value = stringArg(args, key);
    if (value !== undefined) params.push(`${key}=${value}`);
  }
  const title = stringArg(args, "title");
  if (title !== undefined) params.push(JSON.stringify(title));
  if (Array.isArray(args.tasks) && args.tasks.length > 0) params.push(`${args.tasks.length} tasks`);
  if (toolName === "factory_deploy") params.push(args.planOnly === false ? "apply" : "plan");
  for (const [key, label] of [
    ["dryRun", "dry-run"],
    ["step", "step"],
    ["push", "push"],
    ["now", "now"],
    ["purge", "purge"],
  ]) {
    if (args[key] === true) params.push(label);
  }
  const dir = stringArg(args, "dir");
  if (dir !== undefined) params.push(`dir=${dir}`);
  return params;
}

/** Header line of a factory tool call: the tool name, its action and the parameters that identify the call. */
export function renderFactoryCall(toolName: string, args: Record<string, unknown> | undefined, theme: ToolTheme) {
  const values = args ?? {};
  const parts = [theme.fg("toolTitle", theme.bold(toolName))];
  const action = stringArg(values, "action");
  if (action !== undefined) parts.push(theme.fg("accent", action));
  for (const param of callParams(toolName, values)) parts.push(theme.fg("muted", param));
  return linesComponent([parts.join(" ")]);
}

interface ResultView {
  collapsed: string[];
  expanded: string[];
}

function resultText(result: ToolResultLike): string {
  return (result.content ?? [])
    .filter((c) => c.type === "text" && typeof c.text === "string")
    .map((c) => c.text)
    .join("\n")
    .trim();
}

function textLines(text: string): string[] {
  return text ? text.split("\n") : [];
}

function textView(text: string, theme: ToolTheme, color = "toolOutput"): ResultView {
  const lines = textLines(text).map((line) => theme.fg(color, line));
  return { collapsed: lines.slice(0, 1), expanded: lines };
}

function withNote(line: string, note: string | undefined, theme: ToolTheme): string {
  return note ? `${line} ${theme.fg("dim", `· ${note}`)}` : line;
}

function taskCardLine(t: TaskCard, theme: ToolTheme): string {
  const extra = [
    t.needs_reply ? theme.fg("warning", "needs reply") : "",
    t.overdue ? theme.fg("warning", "overdue") : "",
    t.pr ? `PR #${t.pr.number}${t.pr.ci ? ` ${t.pr.ci}` : ""}` : "",
    t.assignee ? `@${t.assignee}` : "",
    formatCostUSD(t.cost_usd) ?? "",
  ].filter(Boolean);
  return `${theme.fg("accent", `${t.tracker}/${t.id}`)} ${t.title}${extra.length ? ` ${theme.fg("dim", `(${extra.join(" · ")})`)}` : ""}`;
}

function stageCounts(stages: StageGroup[] | null | undefined): string | undefined {
  const counts = (stages ?? []).filter((s) => (s.tasks?.length ?? 0) > 0).map((s) => `${s.stage} ${s.tasks?.length}`);
  return counts.length ? counts.join(" · ") : undefined;
}

function stageTaskLines(tasks: TasksInfo, theme: ToolTheme, indent: string): string[] {
  const lines: string[] = [];
  for (const stage of tasks.stages ?? []) {
    const cards = stage.tasks ?? [];
    if (cards.length === 0) continue;
    lines.push(`${indent}${theme.fg("muted", `${stage.stage}${stage.kind ? ` (${stage.kind})` : ""} · ${cards.length}`)}`);
    for (const card of cards) lines.push(`${indent}  ${taskCardLine(card, theme)}`);
  }
  for (const error of tasks.errors ?? []) lines.push(`${indent}${theme.fg("error", `! ${error}`)}`);
  return lines;
}

function factoryLine(f: OverviewFactory, theme: ToolTheme): string {
  const icon = f.error ? theme.fg("error", "✖") : f.status.running ? theme.fg("success", "●") : theme.fg("dim", "○");
  const state = f.error ? theme.fg("error", `error: ${f.error}`) : f.status.running ? "running" : f.status.deployed ? "deployed" : "stopped";
  const parts = [`${f.tasks.total} tasks`];
  if (f.tasks.overdue) parts.push(theme.fg("warning", `${f.tasks.overdue} overdue`));
  const cost = formatCostUSD(extractFactoryCost(f));
  if (cost) parts.push(cost);
  return `${icon} ${theme.bold(f.name)} ${theme.fg("dim", `[${f.surface}]`)} ${state} · ${parts.join(" · ")}`;
}

function isOverview(value: unknown): value is Overview {
  return isRecord(value) && Array.isArray(value.factories);
}

function isTasksInfo(value: unknown): value is TasksInfo {
  return isRecord(value) && typeof value.total === "number" && "stages" in value;
}

function overviewView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (isOverview(details)) {
    const fs = details.factories;
    const running = fs.filter((f) => f.status.running).length;
    const total = fs.reduce((n, f) => n + f.tasks.total, 0);
    const overdue = fs.reduce((n, f) => n + f.tasks.overdue, 0);
    const head = [`${fs.length} factories`, `${running} running`, `${total} tasks`];
    if (overdue) head.push(theme.fg("warning", `${overdue} overdue`));
    const cost = formatCostUSD(extractOverviewCost(details));
    if (cost) head.push(cost);
    const collapsed = [head.join(" · ")];
    const expanded = [head.join(" · ")];
    for (const f of fs) {
      collapsed.push(factoryLine(f, theme));
      const counts = stageCounts(f.tasks.stages);
      if (counts) collapsed.push(`  ${theme.fg("muted", counts)}`);
      expanded.push(factoryLine(f, theme), ...stageTaskLines(f.tasks, theme, "  "));
    }
    if (fs.length === 0) collapsed.push(theme.fg("dim", "no registered factories"));
    return { collapsed, expanded: fs.length ? expanded : collapsed };
  }
  if (isTasksInfo(details)) {
    const head = [`${details.total} tasks`];
    if (details.overdue) head.push(theme.fg("warning", `${details.overdue} overdue`));
    const cost = formatCostUSD(details.cost_usd);
    if (cost) head.push(cost);
    const counts = stageCounts(details.stages);
    return {
      collapsed: [head.join(" · "), ...(counts ? [`  ${theme.fg("muted", counts)}`] : [])],
      expanded: [head.join(" · "), ...stageTaskLines(details, theme, "  ")],
    };
  }
  return textView(text, theme);
}

function deployItemLine(item: DeployItem, theme: ToolTheme): string {
  const [symbol, color] =
    item.action === "create" ? ["+", "success"] : item.action === "update" ? ["~", "warning"] : item.action === "delete" ? ["-", "error"] : ["·", "muted"];
  return `  ${theme.fg(color, `${symbol} ${item.action} ${item.kind} ${item.name}`)}${item.detail ? ` ${theme.fg("dim", `(${item.detail})`)}` : ""}`;
}

function deployView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || !isRecord(details.plan) || !Array.isArray(details.plan.items)) return textView(text, theme);
  const plan = details.plan as unknown as DeployPlan;
  const applied = details.applied === true;
  const status = applied
    ? theme.fg("success", "applied")
    : text.startsWith("user declined")
      ? theme.fg("warning", "declined")
      : theme.fg("accent", "planned");
  const counts = ["create", "update", "delete"]
    .map((action) => [action, plan.items.filter((i) => i.action === action).length] as const)
    .filter(([, n]) => n > 0)
    .map(([action, n]) => `${n} ${action}`);
  const head = `deploy ${status} · surface ${plan.surface} · ${plan.items.length ? counts.join(" · ") || `${plan.items.length} items` : "nothing to change"}`;
  return { collapsed: [head], expanded: [head, ...plan.items.map((item) => deployItemLine(item, theme))] };
}

function isTick(value: unknown): value is TickResult {
  return isRecord(value) && isRecord(value.event) && "effects" in value;
}

function isTrigger(value: unknown): value is TriggerResult {
  return isRecord(value) && (value.mode === "local" || value.mode === "remote") && typeof value.webhook === "string";
}

function isFactoryStatus(value: unknown): value is FactoryStatus {
  return isRecord(value) && typeof value.deployed === "boolean" && typeof value.running === "boolean";
}

function tickView(tick: TickResult | null, theme: ToolTheme, prefix = ""): ResultView {
  if (!tick) return { collapsed: [`${prefix}${theme.fg("muted", "nothing ran")}`], expanded: [`${prefix}${theme.fg("muted", "nothing ran")}`] };
  const effects = tick.effects ?? [];
  const task = tick.facts?.task;
  const mode = tick.dry_run ? theme.fg("warning", "dry-run") : theme.fg("success", "applied");
  const head = `${prefix}${mode} ${tick.applied ?? 0}/${effects.length} effects${task?.id ? ` · ${theme.fg("accent", `${task.tracker}/${task.id}`)} [${task.stage}]` : ""}`;
  const expanded = [head, ...effects.map((e) => `  ${theme.fg("accent", e.kind)} ${theme.fg("dim", `${e.target.kind}:${e.target.id}`)}${e.args ? ` ${JSON.stringify(e.args)}` : ""}`)];
  const run = tick.facts?.run;
  if (run?.node || run?.outcome) {
    expanded.push(`  ${theme.fg("muted", ["run", run.node, run.outcome ? `→ ${run.outcome}` : "", run.note ?? ""].filter(Boolean).join(" "))}`);
  }
  return { collapsed: [head], expanded };
}

function lifecycleView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (details === null) return tickView(null, theme);
  if (isTrigger(details)) {
    if (details.mode === "local") {
      const view = tickView(details.tick, theme, `trigger ${details.webhook}: `);
      if (!details.queued) return view;
      const queued = theme.fg("warning", "queued: the daemon applies it on its next pass");
      return { collapsed: [...view.collapsed, `  ${queued}`], expanded: [...view.expanded, `  ${queued}`] };
    }
    const ok = details.status >= 200 && details.status < 300;
    const head = `trigger ${details.webhook}: ${theme.fg(ok ? "success" : "error", `HTTP ${details.status}`)}`;
    const body = details.response === undefined ? [] : JSON.stringify(details.response, null, 2).split("\n").map((l) => `  ${theme.fg("dim", l)}`);
    return { collapsed: [head], expanded: [head, ...body] };
  }
  if (isTick(details)) return tickView(details, theme);
  if (isFactoryStatus(details)) {
    const running = details.running
      ? theme.fg("success", `running${details.pid ? ` (pid ${details.pid})` : ""}`)
      : theme.fg("muted", "not running");
    const head = `${running} · ${details.deployed ? "deployed" : theme.fg("warning", "not deployed")} · ${details.active_runs} active runs · surface ${details.surface}`;
    return { collapsed: [head], expanded: details.detail ? [head, `  ${theme.fg("dim", details.detail)}`] : [head] };
  }
  if (isRecord(details) && typeof details.action === "string") {
    const done = details.done === true;
    const head = `${details.action}: ${done ? theme.fg("success", "done") : theme.fg("warning", "not done")}`;
    const output = typeof details.output === "string" ? details.output.trim() : done ? "" : text;
    return { collapsed: [head], expanded: [head, ...textLines(output).map((l) => `  ${theme.fg("toolOutput", l)}`)] };
  }
  return textView(text, theme);
}

function createdLine(t: CreatedTask, theme: ToolTheme): string {
  return `  ${theme.fg("accent", `${t.tracker}/${t.id}`)} [${t.stage}] ${t.title}${t.url ? ` ${theme.fg("dim", t.url)}` : ""}`;
}

function submitView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (isRecord(details) && Array.isArray(details.created)) {
    const created = (details as unknown as SubmitResult).created;
    const head = theme.fg("success", `submitted ${created.length} task(s)`);
    const lines = created.map((t) => createdLine(t, theme));
    return { collapsed: [head, ...lines.slice(0, 3)], expanded: [head, ...lines] };
  }
  if (isRecord(details) && typeof details.id === "string" && typeof details.tracker === "string") {
    const task = details as unknown as TaskFacts;
    const head = `${theme.fg("success", "attached")} ${theme.fg("accent", `${task.tracker}/${task.id}`)} [${task.stage}] ${task.title}`;
    return { collapsed: [head], expanded: task.url ? [head, `  ${theme.fg("dim", task.url)}`] : [head] };
  }
  return textView(text, theme);
}

function openView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || typeof details.taskId !== "string") return textView(text, theme);
  const task = details as unknown as ActiveLocalTask;
  const head = `${theme.fg("success", "opened")} ${theme.fg("accent", `${task.tracker}/${task.taskId}`)} ${task.title}`;
  const where = `  ${theme.fg("muted", `${task.branch} · ${task.workDir}`)}`;
  const expanded = [head, where, `  ${theme.fg("dim", `mode ${task.mode} · factory ${task.factory} · env ${task.environment}`)}`];
  if (task.eligibleNode) expanded.push(`  ${theme.fg("dim", `node ${task.eligibleNode}`)}`);
  expanded.push(`  outcomes: ${task.outcomes?.length ? task.outcomes.join(", ") : "none"}`);
  if (task.url) expanded.push(`  ${theme.fg("dim", task.url)}`);
  return { collapsed: [head, where], expanded };
}

function handbackView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || typeof details.released !== "boolean") return textView(text, theme);
  const handback = details as unknown as HandbackResult;
  const head = theme.fg("success", textLines(text)[0] ?? "handed back");
  const flags = [
    handback.released ? "released" : theme.fg("warning", "not released"),
    handback.pushed ? `pushed${handback.head_sha ? ` ${handback.head_sha.slice(0, 7)}` : ""}` : "",
    handback.queued ? theme.fg("warning", "queued: the daemon applies the outcome on its next pass") : "",
  ].filter(Boolean);
  const collapsed = [head, `  ${flags.join(" · ")}`];
  if (!isTick(handback.tick)) return { collapsed, expanded: collapsed };
  return { collapsed, expanded: [...collapsed, ...tickView(handback.tick, theme).expanded.map((l) => `  ${l}`)] };
}

function isDoctorReport(value: unknown): value is DoctorReport {
  return isRecord(value) && typeof value.ok === "boolean" && typeof value.factory === "string" && "findings" in value;
}

const PLUGIN_KINDS = ["plugins", "trackers", "vcs", "surfaces", "event_sources", "notification_channels"];

function pluginNames(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map((v) => (typeof v === "string" ? v : isRecord(v) && typeof v.name === "string" ? v.name : JSON.stringify(v)));
}

function configureView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (isDoctorReport(details)) {
    const findings = details.findings ?? [];
    const head = `${details.factory} [${details.surface}]: ${details.ok ? theme.fg("success", "ok") : theme.fg("error", "problems found")}${findings.length ? ` · ${findings.length} findings` : ""}`;
    const lines = findings.map((f) => {
      const color = f.level === "error" ? "error" : f.level === "warn" || f.level === "warning" ? "warning" : "muted";
      return `  ${theme.fg(color, `${f.level} ${f.check}`)}: ${f.message}${f.fix ? theme.fg("dim", ` → ${f.fix}`) : ""}`;
    });
    return { collapsed: [head], expanded: [head, ...lines] };
  }
  if (isRecord(details) && PLUGIN_KINDS.some((kind) => Array.isArray(details[kind]))) {
    const kinds = PLUGIN_KINDS.filter((kind) => Array.isArray(details[kind]));
    const head = `plugins: ${kinds.map((kind) => `${pluginNames(details[kind]).length} ${kind}`).join(" · ")}`;
    return { collapsed: [head], expanded: [head, ...kinds.map((kind) => `  ${theme.fg("muted", `${kind}:`)} ${pluginNames(details[kind]).join(", ")}`)] };
  }
  if (Array.isArray(details)) {
    const head = `${details.length} registered factories`;
    const lines = details.map((entry) =>
      isRecord(entry) && typeof entry.name === "string" ? `  ${theme.bold(entry.name)}${typeof entry.dir === "string" ? ` ${theme.fg("dim", entry.dir)}` : ""}` : `  ${JSON.stringify(entry)}`,
    );
    return { collapsed: [head], expanded: [head, ...lines] };
  }
  return textView(text, theme);
}

function showTaskView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || !isRecord(details.task)) return textView(text, theme);
  const d = details as unknown as TaskDetail;
  const head = `${theme.fg("accent", `${d.task.tracker}/${d.task.id}`)} [${d.task.stage}] ${d.task.title}`;
  const runs = d.runs ?? [];
  const comments = d.comments ?? [];
  const summary = `  ${theme.fg("muted", `${runs.length} runs · ${comments.length} comments`)}${d.pr?.url ? ` · ${theme.fg("dim", d.pr.url)}` : ""}`;
  const expanded = [head, summary];
  if (d.body?.trim()) expanded.push(...d.body.trim().split("\n").slice(0, 6).map((l) => `  ${theme.fg("toolOutput", l)}`));
  for (const c of comments.slice(-3)) {
    const who = c.author || (c.is_bot ? "bot" : "human");
    expanded.push(`  ${theme.fg("dim", `[${who}]`)} ${(c.body ?? "").trim().split("\n")[0] ?? ""}`);
  }
  return { collapsed: [head, summary], expanded };
}

function replyTaskView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || typeof details.tracker !== "string" || typeof details.id !== "string") return textView(text, theme);
  const r = details as unknown as ReplyResult;
  const head = `${theme.fg("success", "replied")} ${theme.fg("accent", `${r.tracker}/${r.id}`)} ${theme.fg("dim", `(${r.queued ? "queued" : "applied"})`)}`;
  return { collapsed: [head], expanded: isTick(r.tick) ? [head, ...tickView(r.tick, theme).expanded.map((l) => `  ${l}`)] : [head] };
}

function followupTaskView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || typeof details.tracker !== "string" || typeof details.task_id !== "string") return textView(text, theme);
  const f = details as unknown as FollowupResult;
  const color = f.state === "succeeded" ? "success" : "error";
  const tags = [f.resumed ? "resumed" : "fresh", f.container, f.pushed ? "pushed" : ""].filter(Boolean).join(" · ");
  const head = `${theme.fg(color, `followup ${f.state}`)} ${theme.fg("accent", `${f.tracker}/${f.task_id}`)}${tags ? ` ${theme.fg("dim", `(${tags})`)}` : ""}`;
  const body = (f.stdout || f.stderr || "").trim();
  const expanded = body ? [head, ...body.split("\n").map((l) => `  ${l}`)] : [head];
  return { collapsed: [head], expanded };
}

function execTaskView(details: unknown, text: string, theme: ToolTheme): ResultView {
  if (!isRecord(details) || typeof details.tracker !== "string" || typeof details.task_id !== "string") return textView(text, theme);
  const e = details as unknown as ExecTaskResult;
  const color = e.exit_code === 0 ? "success" : "error";
  const tags = [e.container, e.pushed ? "pushed" : ""].filter(Boolean).join(" · ");
  const head = `${theme.fg(color, `exec exit=${e.exit_code}`)} ${theme.fg("accent", `${e.tracker}/${e.task_id}`)}${tags ? ` ${theme.fg("dim", `(${tags})`)}` : ""}`;
  const body = [e.stdout?.trim(), e.stderr?.trim()].filter(Boolean).join("\n");
  const expanded = body ? [head, ...body.split("\n").map((l) => `  ${l}`)] : [head];
  return { collapsed: [head], expanded };
}

function resultView(toolName: string, details: unknown, text: string, theme: ToolTheme): ResultView {
  switch (toolName) {
    case "factory_overview":
      return overviewView(details, text, theme);
    case "factory_deploy":
      return deployView(details, text, theme);
    case "factory_lifecycle":
      return lifecycleView(details, text, theme);
    case "factory_submit_task":
      return submitView(details, text, theme);
    case "factory_task_show":
      return showTaskView(details, text, theme);
    case "factory_task_reply":
      return replyTaskView(details, text, theme);
    case "factory_task_followup":
      return followupTaskView(details, text, theme);
    case "factory_task_exec":
      return execTaskView(details, text, theme);
    case "factory_open_task":
      return openView(details, text, theme);
    case "factory_handback_task":
      return handbackView(details, text, theme);
    case "factory_configure":
      return configureView(details, text, theme);
    default:
      return textView(text, theme);
  }
}

function sameLines(a: string[], b: string[]): boolean {
  return a.length === b.length && a.every((line, i) => line === b[i]);
}

/** Result body of a factory tool: progress while partial, the error text on failure, else a summary that expands. */
export function renderFactoryResult(
  toolName: string,
  result: ToolResultLike,
  options: ToolRenderOptions,
  theme: ToolTheme,
  context?: ToolRenderContext,
) {
  const text = resultText(result);
  if (options.isPartial) return linesComponent([theme.fg("warning", text || "working…")]);
  const view = context?.isError ? textView(text || "failed", theme, "error") : resultView(toolName, result.details, text, theme);
  const lines = [...(options.expanded ? view.expanded : view.collapsed)];
  if (toolName === "factory_lifecycle" && lines.length > 0) lines[0] = withNote(lines[0], formatUsageSummary(result.usage), theme);
  const hint = !options.expanded && !sameLines(view.collapsed, view.expanded) ? context?.keyHint?.("app.tools.expand", "to expand") : undefined;
  if (hint) lines.push(theme.fg("dim", `(${hint})`));
  return linesComponent(lines);
}
