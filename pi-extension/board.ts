import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import type { ActiveLocalTask } from "./local-work.ts";
import { fitWidth } from "./render.ts";
import type { Overview, OverviewFactory, RunView, TaskCard, TaskDetail } from "./types.ts";
import { extractFactoryCost, extractOverviewCost, formatCostUSD, toPiUsage } from "./usage.ts";

function statusLabel(f: OverviewFactory): string {
  if (f.status.running) return "running";
  if (f.status.deployed) return "deployed";
  return "stopped";
}

function factoryIcon(f: OverviewFactory): string {
  if (f.error) return "✖";
  return f.status.running ? "●" : "○";
}

function needsReplyCount(f: OverviewFactory): number {
  return flattenTasks(f).filter((t) => t.needs_reply).length;
}

function factorySummary(f: OverviewFactory, lastKnown?: LastKnownCounts): string {
  const known = lastKnown?.get(f.name);
  const tasks =
    !f.status.running && f.tasks.total === 0 && known
      ? `${known.total} tasks (last seen ${known.ageText} ago)`
      : `${f.tasks.total} tasks`;
  const parts = [`${factoryIcon(f)} ${f.name} [${f.surface}] ${f.error ? `error: ${f.error}` : statusLabel(f)}`, tasks];
  const waiting = needsReplyCount(f);
  if (waiting) parts.push(`${waiting} needs reply`);
  if (f.tasks.overdue) parts.push(`${f.tasks.overdue} overdue`);
  const errors = f.tasks.errors?.length ?? 0;
  if (errors) parts.push(`${errors} errors`);
  const cost = formatCostUSD(extractFactoryCost(f));
  if (cost) parts.push(cost);
  return parts.join(" · ");
}

/** A failed poll and how old the data on screen is, so the board never shows a snapshot as if it were fresh. */
export interface StaleInfo {
  ageText: string;
  error?: string;
}
/** Last good task count per factory, shown while a stopped factory reports none. */
export type LastKnownCounts = ReadonlyMap<string, { total: number; ageText: string }>;
export interface WidgetOptions {
  stale?: StaleInfo;
  lastKnown?: LastKnownCounts;
}
/** Compact age for a status bar: `<1m`, `2m`, `1h 30m`, `2d 2h`. */
export function formatAge(ms: number): string {
  const minutes = Math.floor(Math.max(0, ms) / 60_000);
  if (minutes < 1) return "<1m";
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ${minutes % 60}m`;
  return `${Math.floor(hours / 24)}d ${hours % 24}h`;
}
/** Footer text for all registered factories, or undefined when there is nothing to show. */
export function formatStatusBar(overview: Overview | undefined, active?: ActiveLocalTask, stale?: StaleInfo): string | undefined {
  const parts: string[] = [];
  if (overview && overview.factories.length > 0) {
    const fs = overview.factories;
    const running = fs.filter((f) => f.status.running).length;
    const total = fs.reduce((n, f) => n + f.tasks.total, 0);
    const waiting = fs.reduce((n, f) => n + needsReplyCount(f), 0);
    const overdue = fs.reduce((n, f) => n + f.tasks.overdue, 0);
    const errors = fs.filter((f) => f.error || (f.tasks.errors?.length ?? 0) > 0).length;
    parts.push(`factory ${running}/${fs.length} running`, `${total} tasks`);
    if (waiting) parts.push(`${waiting} needs reply`);
    if (overdue) parts.push(`${overdue} overdue`);
    if (errors) parts.push(`${errors} with errors`);
    const cost = formatCostUSD(extractOverviewCost(overview));
    if (cost) parts.push(cost);
  }
  if (stale) parts.push(overview ? `stale ${stale.ageText}` : `factory: poll failed ${stale.ageText} ago, retrying`);
  if (active) parts.push(`local ${active.tracker}/${active.taskId}`);
  return parts.length ? parts.join(" · ") : undefined;
}

/** Widget lines: one summary per factory plus its non-empty stage counts. */
export function formatWidgetLines(overview: Overview | undefined, maxFactories = 5, options: WidgetOptions = {}): string[] {
  if (!overview) return [];
  const lines: string[] = [];
  for (const f of overview.factories.slice(0, maxFactories)) {
    lines.push(factorySummary(f, options.lastKnown));
    const stages = (f.tasks.stages ?? []).filter((s) => (s.tasks?.length ?? 0) > 0).map((s) => `${s.stage} ${s.tasks?.length}`);
    if (stages.length) lines.push(`  ${stages.join(" · ")}`);
  }
  const hidden = overview.factories.length - maxFactories;
  if (hidden > 0) lines.push(`  … ${hidden} more (/factory board)`);
  if (options.stale) lines.push(`! stale ${options.stale.ageText}, retrying${options.stale.error ? `: ${options.stale.error}` : ""}`);
  return lines;
}

/** Tasks of one factory in stage order, the order the board navigates. */
export function flattenTasks(f: OverviewFactory | undefined): TaskCard[] {
  return (f?.tasks.stages ?? []).flatMap((s) => s.tasks ?? []);
}

function taskMatches(t: TaskCard, query: string): boolean {
  return [t.id, `${t.tracker}/${t.id}`, t.title, t.stage, t.assignee ?? ""].some((value) => value.toLowerCase().includes(query));
}

/** Tasks of one factory in stage order whose id, tracker/id, title, stage or assignee contains `query`, ignoring case. */
export function filterTasks(f: OverviewFactory | undefined, query: string): TaskCard[] {
  const q = query.trim().toLowerCase();
  const tasks = flattenTasks(f);
  return q ? tasks.filter((t) => taskMatches(t, q)) : tasks;
}

export type BoardFocus = "factories" | "tasks";

export type BoardMode =
  | { kind: "browse"; focus: BoardFocus }
  | { kind: "filter"; query: string }
  | { kind: "detail"; factory: OverviewFactory; task: TaskCard; status: "loading" | "ready" | "error"; detail?: TaskDetail; error?: string };

export interface BoardState {
  overview?: Overview;
  factoryIndex: number;
  taskIndex: number;
  /** First visible body line when the board is taller than its viewport. */
  scrollOffset: number;
  /** Applied task filter; the filter mode edits its own query until enter. */
  filter: string;
  mode: BoardMode;
  message?: string;
}

export function createBoardState(overview?: Overview): BoardState {
  return { overview, factoryIndex: 0, taskIndex: 0, scrollOffset: 0, filter: "", mode: { kind: "browse", focus: "factories" } };
}

export interface BoardStyle {
  selected(text: string): string;
  dim(text: string): string;
}

const plainStyle: BoardStyle = { selected: (t) => t, dim: (t) => t };

export const BOARD_HOTKEYS = "↑↓ move · tab switch · / filter · d details · s start · x stop · n submit · o open locally · r refresh · q close";
export const FILTER_HOTKEYS = "type to filter · ↑↓ move · enter apply · esc clear";
export const DETAIL_HOTKEYS = "o open locally · esc back · q close";

const DETAIL_BODY_LINES = 8;
const DETAIL_RUNS = 5;

function taskLine(t: TaskCard): string {
  const extra = [
    t.needs_reply ? "needs reply" : "",
    t.overdue ? "overdue" : "",
    t.pr ? `PR #${t.pr.number}${t.pr.ci ? ` ${t.pr.ci}` : ""}` : "",
    t.assignee ? `@${t.assignee}` : "",
    formatCostUSD(t.cost_usd) ?? "",
  ]
    .filter(Boolean)
    .join(" · ");
  return `${t.tracker}/${t.id} ${t.title}${extra ? ` (${extra})` : ""}`;
}

function activeQuery(state: BoardState): string {
  return state.mode.kind === "filter" ? state.mode.query : state.filter;
}

interface BoardView {
  header: string[];
  body: string[];
  footer: string[];
  /** Body line that must stay visible. */
  selected?: number;
}

type Fit = (text: string, styler?: (t: string) => string) => string;

function browseView(state: BoardState, fit: Fit, style: BoardStyle): BoardView {
  const mode = state.mode;
  const focus: BoardFocus = mode.kind === "browse" ? mode.focus : "tasks";
  const query = activeQuery(state);
  const factories = state.overview?.factories ?? [];
  const head = ["Factory board", state.overview ? `updated ${state.overview.generated_at}` : "loading…"];
  const cost = formatCostUSD(extractOverviewCost(state.overview));
  if (cost) head.push(cost);
  if (mode.kind === "filter") head.push(`filter: ${mode.query}▏`);
  else if (query) head.push(`filter: ${query}`);
  const header = [fit(head.join(" · "))];

  const body: string[] = [];
  let selected: number | undefined;
  if (factories.length === 0) body.push(fit("  no registered factories (/factory setup, or `factory registry add <dir>`)", style.dim));
  factories.forEach((f, i) => {
    const isSelected = i === state.factoryIndex;
    const marker = isSelected ? (focus === "factories" ? "›" : "•") : " ";
    if (isSelected && focus === "factories") selected = body.length;
    body.push(fit(`${marker} ${factorySummary(f)}`, isSelected && focus === "factories" ? style.selected : undefined));
  });
  const current = factories[state.factoryIndex];
  if (current) {
    const q = query.trim().toLowerCase();
    const shown = filterTasks(current, query).length;
    body.push("");
    body.push(fit(`Tasks · ${current.name}${q ? ` · ${shown}/${flattenTasks(current).length} match` : ""}`));
    let index = 0;
    for (const stage of current.tasks.stages ?? []) {
      const tasks = (stage.tasks ?? []).filter((t) => !q || taskMatches(t, q));
      if (tasks.length === 0) continue;
      body.push(fit(`  ${stage.stage}${stage.kind ? ` (${stage.kind})` : ""}`, style.dim));
      for (const t of tasks) {
        const isSelected = focus === "tasks" && index === state.taskIndex;
        if (isSelected) selected = body.length;
        body.push(fit(`  ${isSelected ? "›" : " "} ${taskLine(t)}`, isSelected ? style.selected : undefined));
        index++;
      }
    }
    if (index === 0) body.push(fit(q ? "    no matching tasks" : "    no tasks", style.dim));
    for (const err of current.tasks.errors ?? []) body.push(fit(`  ! ${err}`));
  }
  return { header, body, footer: ["", fit(mode.kind === "filter" ? FILTER_HOTKEYS : BOARD_HOTKEYS, style.dim)], selected };
}

function wrapText(text: string, width: number): string[] {
  const lines: string[] = [];
  for (const paragraph of text.split("\n")) {
    let line = "";
    for (const word of paragraph.split(/\s+/).filter(Boolean)) {
      let rest = word;
      while (Array.from(rest).length > width) {
        if (line) lines.push(line);
        line = "";
        const chars = Array.from(rest);
        lines.push(chars.slice(0, width).join(""));
        rest = chars.slice(width).join("");
      }
      if (!rest) continue;
      if (!line) line = rest;
      else if (Array.from(`${line} ${rest}`).length <= width) line = `${line} ${rest}`;
      else {
        lines.push(line);
        line = rest;
      }
    }
    lines.push(line);
  }
  while (lines.length && !lines.at(-1)) lines.pop();
  return lines;
}

function runCost(run: RunView): number | undefined {
  return run.cost_usd || toPiUsage(run.usage)?.cost.total;
}

function detailView(mode: Extract<BoardMode, { kind: "detail" }>, width: number, fit: Fit, style: BoardStyle): BoardView {
  const { factory, task, detail } = mode;
  const facts = detail?.task;
  const header = [fit(`Task ${task.tracker}/${task.id} · ${factory.name}`)];
  const body: string[] = [fit(facts?.title ?? task.title, style.selected)];
  const meta = [
    `stage ${facts?.stage ?? task.stage}`,
    facts?.state ? `state ${facts.state}` : "",
    `env ${task.environment}`,
    task.assignee ? `@${task.assignee}` : "",
    task.overdue ? "overdue" : "",
    facts?.closed ? "closed" : "",
  ].filter(Boolean);
  body.push(fit(meta.join(" · ")));
  const url = facts?.url ?? task.url;
  if (url) body.push(fit(`url ${url}`));
  const pr = detail?.pr ?? task.pr;
  const branch = detail?.branch ?? detail?.pr?.branch ?? pr?.head;
  if (branch) body.push(fit(`branch ${branch}`));
  if (pr?.number) body.push(fit(`PR #${pr.number}${pr.ci ? ` · CI ${pr.ci}` : ""}${pr.url ? ` · ${pr.url}` : ""}`));
  const runs = detail?.runs ?? [];
  const runsTotal = runs.reduce((sum, run) => sum + (runCost(run) ?? 0), 0);
  const cost = formatCostUSD(task.cost_usd) ?? formatCostUSD(runsTotal);
  if (cost) body.push(fit(`cost ${cost}`));

  if (mode.status === "loading") body.push("", fit("loading task details…", style.dim));
  if (mode.status === "error") body.push("", fit(`! ${mode.error ?? "failed to load task details"}`));
  const text = facts?.body?.trim();
  if (text) {
    const wrapped = wrapText(text, Math.max(10, width - 2));
    body.push("", fit("Description", style.dim));
    for (const line of wrapped.slice(0, DETAIL_BODY_LINES)) body.push(fit(`  ${line}`));
    if (wrapped.length > DETAIL_BODY_LINES) body.push(fit("  …", style.dim));
  }
  if (runs.length) {
    body.push("", fit(`Recent runs (${runs.length})`, style.dim));
    for (const run of runs.slice(-DETAIL_RUNS)) {
      const parts = [run.node ?? "?", run.status ?? "?", run.outcome ? `→ ${run.outcome}` : "", formatCostUSD(runCost(run)) ?? ""].filter(Boolean);
      body.push(fit(`  ${parts.join(" · ")}`));
    }
  }
  return { header, body, footer: ["", fit(DETAIL_HOTKEYS, style.dim)] };
}

/** Pins header and footer and scrolls the body; records the chosen offset in `state.scrollOffset`. */
function viewport(state: BoardState, view: BoardView, maxHeight: number | undefined, fit: Fit, style: BoardStyle): string[] {
  const { header, body, footer } = view;
  if (maxHeight === undefined || header.length + body.length + footer.length <= maxHeight) {
    state.scrollOffset = 0;
    return [...header, ...body, ...footer];
  }
  const room = Math.max(3, maxHeight - header.length - footer.length);
  const rowsFrom = (start: number) => {
    const rows = room - (start > 0 ? 1 : 0);
    return start + rows >= body.length ? rows : rows - 1;
  };
  const maxStart = body.length - (room - 1);
  let start = Math.min(Math.max(0, state.scrollOffset), maxStart);
  if (view.selected !== undefined) {
    if (view.selected < start) start = view.selected < rowsFrom(0) ? 0 : view.selected;
    while (start < maxStart && view.selected >= start + rowsFrom(start)) start++;
  }
  state.scrollOffset = start;
  const rows = rowsFrom(start);
  const below = body.length - start - rows;
  return [
    ...header,
    ...(start > 0 ? [fit(`↑ ${start} more`, style.dim)] : []),
    ...body.slice(start, start + rows),
    ...(below > 0 ? [fit(`↓ ${below} more`, style.dim)] : []),
    ...footer,
  ];
}

/** Board lines fitted to `width`; with `maxHeight`, a scrolled body that keeps the selection visible. */
export function renderBoardLines(state: BoardState, width: number, style: BoardStyle = plainStyle, maxHeight?: number): string[] {
  const fit: Fit = (text, styler) => {
    const fitted = fitWidth(text, width);
    return styler ? styler(fitted) : fitted;
  };
  const view = state.mode.kind === "detail" ? detailView(state.mode, width, fit, style) : browseView(state, fit, style);
  if (state.message) view.footer.push(fit(state.message));
  return viewport(state, view, maxHeight, fit, style);
}

export type BoardAction =
  | { kind: "start" | "stop" | "submit"; factory: OverviewFactory }
  | { kind: "open"; factory: OverviewFactory; task: TaskCard };

export type BoardKey = "up" | "down" | "tab" | "left" | "right" | "confirm" | "cancel" | "backspace";

/** A named key, or typed text (one character, or several when pasted). */
export type BoardInput = { key: BoardKey } | { text: string };

export type BoardEffect = { kind: "close" } | { kind: "refresh" } | { kind: "action"; action: BoardAction } | { kind: "load-detail" };

export interface BoardStep {
  state: BoardState;
  effect?: BoardEffect;
}

export interface BoardStepOptions {
  /** Task details can be loaded: `d` and confirm on a task enter the detail mode. */
  detail?: boolean;
}

function clampBoardState(state: BoardState): BoardState {
  const count = state.overview?.factories.length ?? 0;
  state.factoryIndex = Math.min(Math.max(0, state.factoryIndex), Math.max(0, count - 1));
  const tasks = filterTasks(state.overview?.factories[state.factoryIndex], activeQuery(state)).length;
  state.taskIndex = Math.min(Math.max(0, state.taskIndex), Math.max(0, tasks - 1));
  if (tasks === 0 && state.mode.kind === "browse" && state.mode.focus === "tasks") state.mode = { kind: "browse", focus: "factories" };
  return state;
}

function browseWithTasks(state: BoardState): BoardState {
  state.mode = { kind: "browse", focus: "tasks" };
  return clampBoardState(state);
}

const SELECT_TASK_FIRST = "select a task first (tab to the task list)";

function stepBrowse(state: BoardState, focus: BoardFocus, input: BoardInput, options: BoardStepOptions): BoardStep {
  const key = "key" in input ? input.key : undefined;
  const text = "text" in input ? input.text : undefined;
  const factory = state.overview?.factories[state.factoryIndex];
  const task = focus === "tasks" ? filterTasks(factory, state.filter)[state.taskIndex] : undefined;
  const move = (delta: number) => {
    if (focus === "factories") {
      state.factoryIndex += delta;
      state.taskIndex = 0;
    } else state.taskIndex += delta;
    return { state: clampBoardState(state) };
  };
  const enterDetail = (): BoardStep => {
    if (!factory || !task) return { state: { ...state, message: SELECT_TASK_FIRST } };
    state.mode = { kind: "detail", factory, task, status: "loading" };
    state.scrollOffset = 0;
    return { state, effect: { kind: "load-detail" } };
  };
  if (key === "cancel" || text === "q") return { state, effect: { kind: "close" } };
  if (key === "up" || text === "k") return move(-1);
  if (key === "down" || text === "j") return move(1);
  if (key === "tab" || key === "left" || key === "right") {
    state.mode = { kind: "browse", focus: focus === "factories" ? "tasks" : "factories" };
    return { state: clampBoardState(state) };
  }
  if (text === "/") {
    state.mode = { kind: "filter", query: state.filter };
    return { state: clampBoardState(state) };
  }
  if (text === "r") return { state, effect: { kind: "refresh" } };
  if (factory && (text === "s" || text === "x" || text === "n")) {
    return { state, effect: { kind: "action", action: { kind: text === "s" ? "start" : text === "x" ? "stop" : "submit", factory } } };
  }
  if (text === "d") {
    if (!options.detail) return { state: { ...state, message: "task details are not available here" } };
    return enterDetail();
  }
  if (text === "o") {
    if (factory && task) return { state, effect: { kind: "action", action: { kind: "open", factory, task } } };
    return { state: { ...state, message: SELECT_TASK_FIRST } };
  }
  if (key === "confirm" && factory) {
    if (focus === "factories") return { state: browseWithTasks(state) };
    if (task) return options.detail ? enterDetail() : { state, effect: { kind: "action", action: { kind: "open", factory, task } } };
  }
  return { state };
}

function stepFilter(state: BoardState, query: string, input: BoardInput): BoardStep {
  if ("text" in input) {
    state.mode = { kind: "filter", query: query + input.text };
    state.taskIndex = 0;
    return { state: clampBoardState(state) };
  }
  switch (input.key) {
    case "cancel":
      state.filter = "";
      state.taskIndex = 0;
      return { state: browseWithTasks(state) };
    case "confirm":
      state.filter = query.trim();
      state.taskIndex = 0;
      return { state: browseWithTasks(state) };
    case "backspace":
      state.mode = { kind: "filter", query: Array.from(query).slice(0, -1).join("") };
      state.taskIndex = 0;
      return { state: clampBoardState(state) };
    case "up":
    case "down":
      state.taskIndex += input.key === "up" ? -1 : 1;
      return { state: clampBoardState(state) };
    default:
      return { state };
  }
}

function stepDetail(state: BoardState, mode: Extract<BoardMode, { kind: "detail" }>, input: BoardInput): BoardStep {
  const key = "key" in input ? input.key : undefined;
  const text = "text" in input ? input.text : undefined;
  if (text === "q") return { state, effect: { kind: "close" } };
  if (key === "cancel") {
    state.scrollOffset = 0;
    return { state: browseWithTasks(state) };
  }
  if (text === "o") return { state, effect: { kind: "action", action: { kind: "open", factory: mode.factory, task: mode.task } } };
  if (key === "up" || text === "k") state.scrollOffset = Math.max(0, state.scrollOffset - 1);
  else if (key === "down" || text === "j") state.scrollOffset += 1;
  return { state };
}

/** Next board state for one input, plus what the host must do: close, refresh, run an action or load task details. */
export function stepBoardState(state: BoardState, input: BoardInput, options: BoardStepOptions = {}): BoardStep {
  const next: BoardState = { ...state, message: undefined };
  const mode = next.mode;
  if (mode.kind === "filter") return stepFilter(next, mode.query, input);
  if (mode.kind === "detail") return stepDetail(next, mode, input);
  return stepBrowse(next, mode.focus, input, options);
}

/** Maps raw terminal input to a board input; undefined for keys the board ignores. */
export function boardInput(data: string, matches: (data: string, binding: string) => boolean): BoardInput | undefined {
  if (data === "\t") return { key: "tab" };
  if (data === "\x1b[C") return { key: "right" };
  if (data === "\x1b[D") return { key: "left" };
  if (data === "\x7f" || data === "\b") return { key: "backspace" };
  if (matches(data, "tui.select.cancel")) return { key: "cancel" };
  if (matches(data, "tui.select.up")) return { key: "up" };
  if (matches(data, "tui.select.down")) return { key: "down" };
  if (matches(data, "tui.select.confirm")) return { key: "confirm" };
  if (data && !/[\x00-\x1f\x7f]/.test(data)) return { text: data };
  return undefined;
}

export interface FactoryBoardOptions {
  load: () => Promise<Overview>;
  initial?: Overview;
  /** Runs a board action after the board closes; the returned text is shown when it reopens. */
  onAction: (action: BoardAction) => Promise<string | undefined>;
  /** Loads the detail view of one task; without it the board has no detail mode. */
  showTask?: (factory: OverviewFactory, task: TaskCard) => Promise<TaskDetail>;
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** Interactive multi-factory board. Actions leave the board, run, and reopen it with a result message. */
export async function openFactoryBoard(ctx: ExtensionContext, options: FactoryBoardOptions): Promise<void> {
  if (ctx.mode !== "tui") {
    ctx.ui.notify("The factory board needs the interactive TUI; use /factory status instead.", "warning");
    return;
  }
  let state = createBoardState(options.initial);
  const stepOptions: BoardStepOptions = { detail: options.showTask !== undefined };
  for (;;) {
    const action = await ctx.ui.custom<BoardAction | undefined>(
      (tui, theme, keybindings, done) => {
        const refresh = () => {
          state = { ...state, message: "refreshing…" };
          tui.requestRender();
          options.load().then(
            (overview) => {
              state = clampBoardState({ ...state, overview, message: undefined });
              tui.requestRender();
            },
            (error: unknown) => {
              state = { ...state, message: `refresh failed: ${errorMessage(error)}` };
              tui.requestRender();
            },
          );
        };
        const loadDetail = () => {
          const mode = state.mode;
          if (mode.kind !== "detail" || !options.showTask) return;
          const settle = (next: BoardMode) => {
            if (state.mode !== mode) return;
            state = { ...state, mode: next };
            tui.requestRender();
          };
          options.showTask(mode.factory, mode.task).then(
            (detail) => settle({ ...mode, status: "ready", detail }),
            (error: unknown) => settle({ ...mode, status: "error", error: errorMessage(error) }),
          );
        };
        if (!state.overview) refresh();
        const style: BoardStyle = { selected: (t) => theme.fg("accent", t), dim: (t) => theme.fg("dim", t) };
        return {
          render: (width: number) => {
            const rows = tui.terminal?.rows;
            return renderBoardLines(state, width, style, rows ? Math.max(8, Math.floor(rows * 0.82)) : undefined);
          },
          invalidate() {},
          handleInput(data: string) {
            const input = boardInput(data, (d, binding) => keybindings.matches(d, binding));
            if (!input) return;
            const step = stepBoardState(state, input, stepOptions);
            state = step.state;
            const effect = step.effect;
            if (effect?.kind === "close") return done(undefined);
            if (effect?.kind === "action") return done(effect.action);
            if (effect?.kind === "refresh") return refresh();
            if (effect?.kind === "load-detail") loadDetail();
            tui.requestRender();
          },
        };
      },
      { overlay: true, overlayOptions: { width: "86%", maxHeight: "82%", anchor: "center" } },
    );
    if (!action) return;
    state = { ...state, mode: { kind: "browse", focus: state.mode.kind === "browse" ? state.mode.focus : "tasks" } };
    try {
      state.message = (await options.onAction(action)) ?? undefined;
    } catch (error) {
      state.message = `${action.kind} failed: ${errorMessage(error)}`;
    }
    state = clampBoardState({ ...state, overview: await options.load().catch(() => state.overview) });
  }
}
