import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import type { ActiveLocalTask } from "./local-work.ts";
import type { Overview, OverviewFactory, TaskCard } from "./types.ts";

function statusLabel(f: OverviewFactory): string {
  if (f.status.running) return "running";
  if (f.status.deployed) return "deployed";
  return "stopped";
}

function factoryIcon(f: OverviewFactory): string {
  if (f.error) return "✖";
  return f.status.running ? "●" : "○";
}

function factorySummary(f: OverviewFactory): string {
  const parts = [`${factoryIcon(f)} ${f.name} [${f.surface}] ${f.error ? `error: ${f.error}` : statusLabel(f)}`, `${f.tasks.total} tasks`];
  if (f.tasks.overdue) parts.push(`${f.tasks.overdue} overdue`);
  const errors = f.tasks.errors?.length ?? 0;
  if (errors) parts.push(`${errors} errors`);
  return parts.join(" · ");
}

/** Footer text for all registered factories, or undefined when there is nothing to show. */
export function formatStatusBar(overview: Overview | undefined, active?: ActiveLocalTask): string | undefined {
  const parts: string[] = [];
  if (overview && overview.factories.length > 0) {
    const fs = overview.factories;
    const running = fs.filter((f) => f.status.running).length;
    const total = fs.reduce((n, f) => n + f.tasks.total, 0);
    const overdue = fs.reduce((n, f) => n + f.tasks.overdue, 0);
    const errors = fs.filter((f) => f.error || (f.tasks.errors?.length ?? 0) > 0).length;
    parts.push(`factory ${running}/${fs.length} running`, `${total} tasks`);
    if (overdue) parts.push(`${overdue} overdue`);
    if (errors) parts.push(`${errors} with errors`);
  }
  if (active) parts.push(`local ${active.tracker}/${active.taskId}`);
  return parts.length ? parts.join(" · ") : undefined;
}

/** Widget lines: one summary per factory plus its non-empty stage counts. */
export function formatWidgetLines(overview: Overview | undefined, maxFactories = 5): string[] {
  if (!overview) return [];
  const lines: string[] = [];
  for (const f of overview.factories.slice(0, maxFactories)) {
    lines.push(factorySummary(f));
    const stages = (f.tasks.stages ?? []).filter((s) => (s.tasks?.length ?? 0) > 0).map((s) => `${s.stage} ${s.tasks?.length}`);
    if (stages.length) lines.push(`  ${stages.join(" · ")}`);
  }
  const hidden = overview.factories.length - maxFactories;
  if (hidden > 0) lines.push(`  … ${hidden} more (/factory board)`);
  return lines;
}

/** Tasks of one factory in stage order, the order the board navigates. */
export function flattenTasks(f: OverviewFactory | undefined): TaskCard[] {
  return (f?.tasks.stages ?? []).flatMap((s) => s.tasks ?? []);
}

export type BoardFocus = "factories" | "tasks";

export interface BoardState {
  overview?: Overview;
  factoryIndex: number;
  taskIndex: number;
  focus: BoardFocus;
  message?: string;
}

export interface BoardStyle {
  selected(text: string): string;
  dim(text: string): string;
}

const plainStyle: BoardStyle = { selected: (t) => t, dim: (t) => t };

export const BOARD_HOTKEYS = "↑↓ move · tab switch · s start · x stop · n submit · o open locally · r refresh · q close";

function fit(text: string, width: number): string {
  return text.length <= width ? text : `${text.slice(0, Math.max(0, width - 1))}…`;
}

function taskLine(t: TaskCard): string {
  const extra = [t.overdue ? "overdue" : "", t.pr ? `PR #${t.pr.number}${t.pr.ci ? ` ${t.pr.ci}` : ""}` : "", t.assignee ? `@${t.assignee}` : ""]
    .filter(Boolean)
    .join(" · ");
  return `${t.tracker}/${t.id} ${t.title}${extra ? ` (${extra})` : ""}`;
}

export function renderBoardLines(state: BoardState, width: number, style: BoardStyle = plainStyle): string[] {
  const lines: string[] = [];
  const push = (text: string, styler?: (t: string) => string) => {
    const fitted = fit(text, width);
    lines.push(styler ? styler(fitted) : fitted);
  };
  const factories = state.overview?.factories ?? [];
  push(`Factory board${state.overview ? ` · updated ${state.overview.generated_at}` : " · loading…"}`);
  if (factories.length === 0) {
    push("  no registered factories (/factory setup, or `factory registry add <dir>`)", style.dim);
  }
  factories.forEach((f, i) => {
    const selected = i === state.factoryIndex;
    const marker = selected ? (state.focus === "factories" ? "›" : "•") : " ";
    push(`${marker} ${factorySummary(f)}`, selected && state.focus === "factories" ? style.selected : undefined);
  });
  const current = factories[state.factoryIndex];
  if (current) {
    push("");
    push(`Tasks · ${current.name}`);
    let index = 0;
    for (const stage of current.tasks.stages ?? []) {
      const tasks = stage.tasks ?? [];
      if (tasks.length === 0) continue;
      push(`  ${stage.stage}${stage.kind ? ` (${stage.kind})` : ""}`, style.dim);
      for (const t of tasks) {
        const selected = state.focus === "tasks" && index === state.taskIndex;
        push(`  ${selected ? "›" : " "} ${taskLine(t)}`, selected ? style.selected : undefined);
        index++;
      }
    }
    if (index === 0) push("    no tasks", style.dim);
    for (const err of current.tasks.errors ?? []) push(`  ! ${err}`);
  }
  push("");
  push(BOARD_HOTKEYS, style.dim);
  if (state.message) push(state.message);
  return lines;
}

export type BoardAction =
  | { kind: "start" | "stop" | "submit"; factory: OverviewFactory }
  | { kind: "open"; factory: OverviewFactory; task: TaskCard };

export interface FactoryBoardOptions {
  load: () => Promise<Overview>;
  initial?: Overview;
  /** Runs a board action after the board closes; the returned text is shown when it reopens. */
  onAction: (action: BoardAction) => Promise<string | undefined>;
}

/** Interactive multi-factory board. Actions leave the board, run, and reopen it with a result message. */
export async function openFactoryBoard(ctx: ExtensionContext, options: FactoryBoardOptions): Promise<void> {
  if (ctx.mode !== "tui") {
    ctx.ui.notify("The factory board needs the interactive TUI; use /factory status instead.", "warning");
    return;
  }
  const state: BoardState = { overview: options.initial, factoryIndex: 0, taskIndex: 0, focus: "factories" };
  for (;;) {
    const action = await ctx.ui.custom<BoardAction | undefined>((tui, theme, keybindings, done) => {
      const refresh = () => {
        state.message = "refreshing…";
        tui.requestRender();
        options.load().then(
          (overview) => {
            state.overview = overview;
            state.message = undefined;
            clamp();
            tui.requestRender();
          },
          (error: unknown) => {
            state.message = `refresh failed: ${error instanceof Error ? error.message : String(error)}`;
            tui.requestRender();
          },
        );
      };
      const clamp = () => {
        const count = state.overview?.factories.length ?? 0;
        state.factoryIndex = Math.min(Math.max(0, state.factoryIndex), Math.max(0, count - 1));
        const tasks = flattenTasks(state.overview?.factories[state.factoryIndex]).length;
        state.taskIndex = Math.min(Math.max(0, state.taskIndex), Math.max(0, tasks - 1));
        if (tasks === 0 && state.focus === "tasks") state.focus = "factories";
      };
      const move = (delta: number) => {
        if (state.focus === "factories") {
          state.factoryIndex += delta;
          state.taskIndex = 0;
        } else state.taskIndex += delta;
        clamp();
      };
      if (!state.overview) refresh();
      const style: BoardStyle = { selected: (t) => theme.fg("accent", t), dim: (t) => theme.fg("dim", t) };
      return {
        render: (width: number) => renderBoardLines(state, width, style),
        invalidate() {},
        handleInput(data: string) {
          const factory = state.overview?.factories[state.factoryIndex];
          const task = flattenTasks(factory)[state.taskIndex];
          state.message = undefined;
          if (data === "q" || keybindings.matches(data, "tui.select.cancel")) return done(undefined);
          if (keybindings.matches(data, "tui.select.up")) move(-1);
          else if (keybindings.matches(data, "tui.select.down")) move(1);
          else if (data === "\t" || data === "\x1b[C" || data === "\x1b[D") {
            state.focus = state.focus === "factories" ? "tasks" : "factories";
            clamp();
          } else if (data === "r") return refresh();
          else if (factory && (data === "s" || data === "x" || data === "n")) {
            return done({ kind: data === "s" ? "start" : data === "x" ? "stop" : "submit", factory });
          } else if (factory && (data === "o" || keybindings.matches(data, "tui.select.confirm"))) {
            if (state.focus === "tasks" && task) return done({ kind: "open", factory, task });
            if (data === "o") state.message = "select a task first (tab to the task list)";
            else {
              state.focus = "tasks";
              clamp();
            }
          }
          tui.requestRender();
        },
      };
    });
    if (!action) return;
    try {
      state.message = (await options.onAction(action)) ?? undefined;
    } catch (error) {
      state.message = `${action.kind} failed: ${error instanceof Error ? error.message : String(error)}`;
    }
    state.overview = await options.load().catch(() => state.overview);
  }
}
