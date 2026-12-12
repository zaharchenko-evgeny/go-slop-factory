import assert from "node:assert/strict";
import { test } from "node:test";

import {
  BOARD_HOTKEYS,
  boardInput,
  createBoardState,
  DETAIL_HOTKEYS,
  filterTasks,
  flattenTasks,
  formatAge,
  formatStatusBar,
  formatWidgetLines,
  renderBoardLines,
  stepBoardState,
  type BoardInput,
  type BoardState,
  type BoardStepOptions,
} from "./board.ts";
import { fitWidth, linesComponent, renderFactoryCall, renderFactoryResult, visibleLength, type ToolTheme } from "./render.ts";
import type { Overview, OverviewFactory, TaskCard, TaskDetail, TickResult } from "./types.ts";

function card(id: string, title: string, stage: string, extra: Partial<TaskCard> = {}): TaskCard {
  return { tracker: "gh", id, environment: "dev", title, stage, labels: null, stage_age_minutes: 0, overdue: false, ...extra };
}

function factory(name: string, cards: TaskCard[], extra: Partial<OverviewFactory> = {}): OverviewFactory {
  const stages = [...new Set(cards.map((c) => c.stage))].map((stage) => ({ stage, kind: "agent", tasks: cards.filter((c) => c.stage === stage) }));
  return {
    name,
    dir: `/work/${name}`,
    surface: "local",
    status: { surface: "local", deployed: true, running: true, active_runs: 0 },
    tasks: { stages, total: cards.length, overdue: cards.filter((c) => c.overdue).length, errors: null },
    ...extra,
  };
}

const slop = factory("slop", [
  card("12", "Fix login", "backlog", { overdue: true }),
  card("13", "Add search", "build", { assignee: "alice" }),
  card("14", "Refactor auth", "build", { pr: { number: 7, ci: "passing", head: "feat/auth", url: "https://x/pr/7" } }),
]);
const docs = factory("docs", [], { surface: "air", status: { surface: "air", deployed: false, running: false, active_runs: 0 } });
const overview: Overview = { generated_at: "2024-01-01T00:00:00Z", factories: [slop, docs] };

function costed(): Overview {
  return {
    generated_at: "now",
    factories: [factory("paid", [card("1", "A", "build", { cost_usd: 0.5 }), card("2", "B", "build", { cost_usd: 0.25 })])],
  };
}

function steps(state: BoardState, inputs: BoardInput[], options: BoardStepOptions = {}): BoardState {
  return inputs.reduce((s, input) => stepBoardState(s, input, options).state, state);
}

const key = (k: Extract<BoardInput, { key: unknown }>["key"]): BoardInput => ({ key: k });
const text = (t: string): BoardInput => ({ text: t });

const theme: ToolTheme = { fg: (color, t) => `[${color}]${t}`, bold: (t) => `*${t}*` };
const ESC = "\x1b";

test("visibleLength ignores ANSI color escapes", () => {
  assert.equal(visibleLength("plain"), 5);
  assert.equal(visibleLength(`${ESC}[31mred${ESC}[0m`), 3);
  assert.equal(visibleLength(`${ESC}[1;32mok${ESC}[39m!`), 3);
  assert.equal(visibleLength("●○"), 2);
});

test("fitWidth clips visible characters and resets colors cut mid-way", () => {
  assert.equal(fitWidth("short", 10), "short");
  assert.equal(fitWidth("exactly", 7), "exactly");
  assert.equal(fitWidth("truncate me", 5), "trun…");
  assert.equal(fitWidth("abc", 0), "");
  assert.equal(fitWidth(`${ESC}[31mred text${ESC}[0m`, 10), `${ESC}[31mred text${ESC}[0m`);
  const clipped = fitWidth(`${ESC}[31mred text here${ESC}[0m`, 6);
  assert.equal(clipped, `${ESC}[31mred t…${ESC}[0m`);
  assert.equal(visibleLength(clipped), 6);
  assert.equal(fitWidth(`plain then ${ESC}[31mred`, 6), "plain…");
});

test("linesComponent fits every line and splits newlines", () => {
  const component = linesComponent(["first line", "a\nb"]);
  assert.deepEqual(component.render(5), ["firs…", "a", "b"]);
});

test("formatStatusBar and formatWidgetLines without cost keep their output", () => {
  assert.equal(formatStatusBar(undefined), undefined);
  assert.equal(formatStatusBar(overview), "factory 1/2 running · 3 tasks · 1 overdue");
  assert.equal(formatStatusBar(overview, { tracker: "gh", taskId: "12" } as never), "factory 1/2 running · 3 tasks · 1 overdue · local gh/12");
  assert.deepEqual(formatWidgetLines(overview), [
    "● slop [local] running · 3 tasks · 1 overdue",
    "  backlog 1 · build 2",
    "○ docs [air] stopped · 0 tasks",
  ]);
});

test("formatStatusBar and formatWidgetLines show positive cost", () => {
  assert.equal(formatStatusBar(costed()), "factory 1/1 running · 2 tasks · $0.75");
  assert.deepEqual(formatWidgetLines(costed()), ["● paid [local] running · 2 tasks · $0.75", "  build 2"]);
  const zero: Overview = { generated_at: "now", factories: [factory("free", [], { cost_usd: 0 })] };
  assert.equal(formatStatusBar(zero), "factory 1/1 running · 0 tasks");
});

test("formatAge renders minutes, hours and days", () => {
  assert.equal(formatAge(0), "<1m");
  assert.equal(formatAge(59_000), "<1m");
  assert.equal(formatAge(2 * 60_000), "2m");
  assert.equal(formatAge(90 * 60_000), "1h 30m");
  assert.equal(formatAge(50 * 60 * 60_000), "2d 2h");
});

test("a stale board keeps the last snapshot and names the failed poll", () => {
  const stale = { ageText: "2m", error: "lookup api.github.com: no such host" };
  assert.equal(formatStatusBar(overview, undefined, stale), "factory 1/2 running · 3 tasks · 1 overdue · stale 2m");
  assert.deepEqual(formatWidgetLines(overview, 5, { stale }).slice(-1), ["! stale 2m, retrying: lookup api.github.com: no such host"]);
  assert.equal(formatStatusBar(undefined, undefined, stale), "factory: poll failed 2m ago, retrying", "no snapshot yet, so the bar says why");
});

test("a stopped factory keeps its last known task count", () => {
  const stopped: Overview = {
    generated_at: "now",
    factories: [factory("slop", [], { status: { surface: "local", deployed: false, running: false, active_runs: 0 } })],
  };
  assert.deepEqual(formatWidgetLines(stopped), ["○ slop [local] stopped · 0 tasks"]);
  const deployed = { ...stopped.factories[0], status: { surface: "local", deployed: true, running: false, active_runs: 0 } };
  assert.deepEqual(formatWidgetLines({ ...stopped, factories: [deployed] }), ["○ slop [local] deployed · 0 tasks"]);
  const lastKnown = new Map([["slop", { total: 17, ageText: "3m" }]]);
  assert.deepEqual(formatWidgetLines(stopped, 5, { lastKnown }), ["○ slop [local] stopped · 17 tasks (last seen 3m ago)"]);
  assert.deepEqual(formatWidgetLines({ ...stopped, factories: [deployed] }, 5, { lastKnown }), [
    "○ slop [local] deployed · 17 tasks (last seen 3m ago)",
  ]);
});

test("filterTasks matches id, tracker/id, title, stage and assignee ignoring case", () => {
  assert.equal(flattenTasks(slop).length, 3);
  assert.deepEqual(filterTasks(slop, "").map((t) => t.id), ["12", "13", "14"]);
  assert.deepEqual(filterTasks(slop, "LOGIN").map((t) => t.id), ["12"]);
  assert.deepEqual(filterTasks(slop, "gh/13").map((t) => t.id), ["13"]);
  assert.deepEqual(filterTasks(slop, "build").map((t) => t.id), ["13", "14"]);
  assert.deepEqual(filterTasks(slop, "Alice").map((t) => t.id), ["13"]);
  assert.deepEqual(filterTasks(undefined, "x"), []);
});

test("renderBoardLines lists factories and tasks within the width", () => {
  const state = createBoardState(overview);
  assert.deepEqual(state.mode, { kind: "browse", focus: "factories" });
  const lines = renderBoardLines(state, 200);
  assert.equal(lines[0], "Factory board · updated 2024-01-01T00:00:00Z");
  assert.ok(lines.includes("› ● slop [local] running · 3 tasks · 1 overdue"));
  assert.ok(lines.includes("    gh/12 Fix login (overdue)"));
  assert.ok(lines.includes("    gh/14 Refactor auth (PR #7 passing)"));
  assert.ok(lines.includes(BOARD_HOTKEYS));
  assert.ok(renderBoardLines(state, 20).every((l) => visibleLength(l) <= 20));
  assert.ok(renderBoardLines(createBoardState(), 80)[0].includes("loading"));
  const paid = renderBoardLines(createBoardState(costed()), 200);
  assert.equal(paid[0], "Factory board · updated now · $0.75");
  assert.ok(paid.includes("    gh/1 A ($0.50)"));
});

test("stepBoardState moves, switches focus and closes", () => {
  let state = createBoardState(overview);
  state = steps(state, [key("down")]);
  assert.equal(state.factoryIndex, 1);
  state = steps(state, [key("down"), text("k")]);
  assert.equal(state.factoryIndex, 0, "clamped at the last factory, then k moves up");
  state = steps(state, [key("tab")]);
  assert.deepEqual(state.mode, { kind: "browse", focus: "tasks" });
  state = steps(state, [text("j"), key("down"), key("down")]);
  assert.equal(state.taskIndex, 2);
  assert.ok(renderBoardLines(state, 200).includes("  › gh/14 Refactor auth (PR #7 passing)"));
  assert.ok(renderBoardLines(state, 200).includes("• ● slop [local] running · 3 tasks · 1 overdue"));
  state = steps(state, [key("left")]);
  assert.deepEqual(state.mode, { kind: "browse", focus: "factories" });

  const docsState = steps(createBoardState(overview), [key("down"), key("right")]);
  assert.deepEqual(docsState.mode, { kind: "browse", focus: "factories" }, "no tasks keeps the factory focus");

  assert.deepEqual(stepBoardState(state, text("q")).effect, { kind: "close" });
  assert.deepEqual(stepBoardState(state, key("cancel")).effect, { kind: "close" });
  assert.deepEqual(stepBoardState(state, text("r")).effect, { kind: "refresh" });
  assert.deepEqual(stepBoardState(state, text("s")).effect, { kind: "action", action: { kind: "start", factory: slop } });
  assert.deepEqual(stepBoardState(state, text("x")).effect, { kind: "action", action: { kind: "stop", factory: slop } });
  assert.deepEqual(stepBoardState(state, text("n")).effect, { kind: "action", action: { kind: "submit", factory: slop } });
  const noTask = stepBoardState(state, text("o"));
  assert.equal(noTask.effect, undefined);
  assert.match(noTask.state.message ?? "", /select a task first/);
  assert.equal(stepBoardState(noTask.state, key("down")).state.message, undefined, "the next input clears the message");
});

test("confirm focuses tasks, then opens the task without a detail loader", () => {
  const onTasks = steps(createBoardState(overview), [key("confirm")]);
  assert.deepEqual(onTasks.mode, { kind: "browse", focus: "tasks" });
  assert.deepEqual(stepBoardState(onTasks, key("confirm")).effect, { kind: "action", action: { kind: "open", factory: slop, task: slop.tasks.stages?.[0].tasks?.[0] } });
  assert.deepEqual(stepBoardState(onTasks, text("o")).effect?.kind, "action");
  assert.match(stepBoardState(onTasks, text("d")).state.message ?? "", /not available/);
});

test("slash filter types, deletes, applies and clears", () => {
  let state = steps(createBoardState(overview), [text("/")]);
  assert.deepEqual(state.mode, { kind: "filter", query: "" });
  state = steps(state, [text("b"), text("u"), text("x")]);
  assert.deepEqual(state.mode, { kind: "filter", query: "bux" });
  let lines = renderBoardLines(state, 200);
  assert.ok(lines[0].endsWith("filter: bux▏"));
  assert.ok(lines.includes("    no matching tasks"));
  assert.ok(lines.some((l) => l.startsWith("type to filter")));
  state = steps(state, [key("backspace"), text("q")]);
  assert.deepEqual(state.mode, { kind: "filter", query: "buq" }, "q is typed text in the filter");
  state = steps(state, [key("backspace"), key("backspace"), text("uild")]);
  lines = renderBoardLines(state, 200);
  assert.ok(lines.includes("Tasks · slop · 2/3 match"));
  assert.ok(!lines.some((l) => l.includes("Fix login")));
  assert.ok(lines.includes("  › gh/13 Add search (@alice)"));

  state = steps(state, [key("down"), key("confirm")]);
  assert.equal(state.filter, "build");
  assert.deepEqual(state.mode, { kind: "browse", focus: "tasks" });
  assert.equal(state.taskIndex, 0);
  assert.equal(renderBoardLines(state, 200)[0], "Factory board · updated 2024-01-01T00:00:00Z · filter: build");
  state = steps(state, [key("down")]);
  assert.deepEqual(stepBoardState(state, text("o")).effect, { kind: "action", action: { kind: "open", factory: slop, task: filterTasks(slop, "build")[1] } });

  state = steps(state, [text("/")]);
  assert.deepEqual(state.mode, { kind: "filter", query: "build" }, "the filter mode starts from the applied filter");
  state = steps(state, [key("cancel")]);
  assert.equal(state.filter, "");
  assert.equal(state.mode.kind, "browse");
  assert.equal(renderBoardLines(state, 200)[0], "Factory board · updated 2024-01-01T00:00:00Z");
});

test("maxHeight scrolls the body with markers and pins header and footer", () => {
  const cards = Array.from({ length: 20 }, (_, i) => card(String(i + 1), `Task ${i + 1}`, "build"));
  const big: Overview = { generated_at: "now", factories: [factory("big", cards)] };
  let state = steps(createBoardState(big), [key("tab")]);
  let lines = renderBoardLines(state, 80, undefined, 10);
  assert.equal(lines.length, 10);
  assert.equal(lines[0], "Factory board · updated now");
  assert.ok(lines.at(-1)?.startsWith("↑↓ move"));
  assert.match(lines.at(-3) ?? "", /^↓ \d+ more$/);
  assert.ok(!lines.some((l) => l.startsWith("↑ ")));
  assert.ok(lines.includes("  › gh/1 Task 1"));

  state = steps(state, Array.from({ length: 10 }, () => key("down")));
  lines = renderBoardLines(state, 80, undefined, 10);
  assert.equal(lines.length, 10);
  assert.match(lines[1], /^↑ \d+ more$/);
  assert.match(lines.at(-3) ?? "", /^↓ \d+ more$/);
  assert.ok(lines.includes("  › gh/11 Task 11"));
  assert.ok(state.scrollOffset > 0);

  state = steps(state, Array.from({ length: 30 }, () => key("down")));
  lines = renderBoardLines(state, 80, undefined, 10);
  assert.ok(lines.includes("  › gh/20 Task 20"));
  assert.ok(!lines.some((l) => l.startsWith("↓ ")));

  state = steps(state, Array.from({ length: 30 }, () => key("up")));
  lines = renderBoardLines(state, 80, undefined, 10);
  assert.ok(lines.includes("  › gh/1 Task 1"));
  assert.ok(!lines.some((l) => l.startsWith("↑ ")));

  const withMessage = { ...state, message: "started" };
  lines = renderBoardLines(withMessage, 80, undefined, 10);
  assert.equal(lines.length, 10);
  assert.equal(lines.at(-1), "started");
  assert.equal(renderBoardLines(createBoardState(overview), 80, undefined, 100).length, renderBoardLines(createBoardState(overview), 80).length);
});

const detail: TaskDetail = {
  task: { id: "13", tracker: "gh", title: "Add search", stage: "build", url: "https://x/13", body: "Search the index by title and body.\nKeep it fast." },
  pr: { number: 9, ci: "failing", url: "https://x/pr/9", branch: "feat/search" },
  history: null,
  comments: null,
  runs: [
    { node: "plan", status: "finished", outcome: "ok", cost_usd: 0.1 },
    { node: "build", status: "running", usage: { input_tokens: 10, cost_usd: 0.02 } },
  ],
};

test("detail mode loads, shows the task, opens it and goes back", () => {
  const options = { detail: true };
  const onTask = steps(createBoardState(overview), [key("tab"), key("down")]);
  const entered = stepBoardState(onTask, text("d"), options);
  assert.deepEqual(entered.effect, { kind: "load-detail" });
  const mode = entered.state.mode;
  assert.equal(mode.kind, "detail");
  if (mode.kind !== "detail") return;
  assert.equal(mode.status, "loading");
  assert.equal(mode.task.id, "13");
  let lines = renderBoardLines(entered.state, 120);
  assert.equal(lines[0], "Task gh/13 · slop");
  assert.ok(lines.includes("loading task details…"));
  assert.ok(lines.includes(DETAIL_HOTKEYS));

  assert.deepEqual(stepBoardState(onTask, key("confirm"), options).effect, { kind: "load-detail" }, "confirm enters detail with a loader");

  const ready: BoardState = { ...entered.state, mode: { ...mode, status: "ready", detail } };
  lines = renderBoardLines(ready, 120);
  assert.ok(lines.includes("Add search"));
  assert.ok(lines.includes("stage build · env dev · @alice"));
  assert.ok(lines.includes("url https://x/13"));
  assert.ok(lines.includes("branch feat/search"));
  assert.ok(lines.includes("PR #9 · CI failing · https://x/pr/9"));
  assert.ok(lines.includes("cost $0.12"));
  assert.ok(lines.includes("  Search the index by title and body."));
  assert.ok(lines.includes("  Keep it fast."));
  assert.ok(lines.includes("Recent runs (2)"));
  assert.ok(lines.includes("  plan · finished · → ok · $0.10"));
  assert.ok(lines.includes("  build · running · $0.02"));
  assert.ok(renderBoardLines(ready, 30).every((l) => visibleLength(l) <= 30));
  const wrapped = renderBoardLines(ready, 20);
  assert.ok(wrapped.includes("  Search the index"));

  const failed: BoardState = { ...entered.state, mode: { ...mode, status: "error", error: "boom" } };
  assert.ok(renderBoardLines(failed, 120).includes("! boom"));

  assert.deepEqual(stepBoardState(ready, text("o")).effect, { kind: "action", action: { kind: "open", factory: slop, task: mode.task } });
  assert.deepEqual(stepBoardState(ready, text("q")).effect, { kind: "close" });
  const kept = stepBoardState(ready, text("z"));
  assert.equal(kept.state.mode, ready.mode, "other keys keep the same detail mode object");
  const back = stepBoardState(ready, key("cancel"));
  assert.equal(back.effect, undefined);
  assert.deepEqual(back.state.mode, { kind: "browse", focus: "tasks" });
  assert.equal(back.state.taskIndex, 1);
});

test("boardInput maps raw terminal data", () => {
  const matches = (data: string, binding: string) =>
    ({ "tui.select.cancel": "\x1b", "tui.select.up": "\x1b[A", "tui.select.down": "\x1b[B", "tui.select.confirm": "\r" })[binding] === data;
  assert.deepEqual(boardInput("\t", matches), { key: "tab" });
  assert.deepEqual(boardInput("\x1b[C", matches), { key: "right" });
  assert.deepEqual(boardInput("\x1b", matches), { key: "cancel" });
  assert.deepEqual(boardInput("\x1b[A", matches), { key: "up" });
  assert.deepEqual(boardInput("\r", matches), { key: "confirm" });
  assert.deepEqual(boardInput("\x7f", matches), { key: "backspace" });
  assert.deepEqual(boardInput("q", matches), { text: "q" });
  assert.equal(boardInput("\x1b[Z", matches), undefined);
});

function render(component: { render(width: number): string[] }): string[] {
  return component.render(500);
}

const hint = { keyHint: (action: string, desc: string) => `${action === "app.tools.expand" ? "ctrl+o" : action} ${desc}` };

function result(details: unknown, textOut = "") {
  return { content: [{ type: "text", text: textOut }], details };
}

test("renderFactoryCall shows the tool name and key parameters", () => {
  assert.deepEqual(render(renderFactoryCall("factory_overview", undefined, theme)), ["[toolTitle]*factory_overview*"]);
  assert.deepEqual(render(renderFactoryCall("factory_lifecycle", { action: "run", ref: "12", dryRun: true, dir: "/w" }, theme)), [
    "[toolTitle]*factory_lifecycle* [accent]run [muted]ref=12 [muted]dry-run [muted]dir=/w",
  ]);
  assert.deepEqual(render(renderFactoryCall("factory_lifecycle", { action: "trigger", webhook: "push" }, theme)), [
    "[toolTitle]*factory_lifecycle* [accent]trigger [muted]webhook=push",
  ]);
  assert.deepEqual(render(renderFactoryCall("factory_deploy", {}, theme)), ["[toolTitle]*factory_deploy* [muted]plan"]);
  assert.deepEqual(render(renderFactoryCall("factory_deploy", { planOnly: false }, theme)), ["[toolTitle]*factory_deploy* [muted]apply"]);
  assert.deepEqual(render(renderFactoryCall("factory_open_task", { ref: "7", mode: "pane" }, theme)), ["[toolTitle]*factory_open_task* [muted]ref=7 [muted]mode=pane"]);
  assert.deepEqual(render(renderFactoryCall("factory_submit_task", { title: "Fix it", tasks: [] }, theme)), ['[toolTitle]*factory_submit_task* [muted]"Fix it"']);
  assert.deepEqual(render(renderFactoryCall("factory_submit_task", { tasks: [{}, {}] }, theme)), ["[toolTitle]*factory_submit_task* [muted]2 tasks"]);
  assert.ok(renderFactoryCall("factory_configure", { action: "doctor", dir: "/a/very/long/dir" }, theme).render(20).every((l) => visibleLength(l) <= 20));
});

test("renderFactoryResult shows partial progress and errors", () => {
  assert.deepEqual(render(renderFactoryResult("factory_deploy", result(undefined, "planning…"), { isPartial: true }, theme)), ["[warning]planning…"]);
  assert.deepEqual(render(renderFactoryResult("factory_deploy", result(undefined), { isPartial: true }, theme)), ["[warning]working…"]);
  const error = result(undefined, "factory deploy failed\nexit 1");
  assert.deepEqual(render(renderFactoryResult("factory_deploy", error, {}, theme, { isError: true, ...hint })), [
    "[error]factory deploy failed",
    "[dim](ctrl+o to expand)",
  ]);
  assert.deepEqual(render(renderFactoryResult("factory_deploy", error, { expanded: true }, theme, { isError: true, ...hint })), [
    "[error]factory deploy failed",
    "[error]exit 1",
  ]);
});

test("renderFactoryResult summarizes factory_overview without raw JSON", () => {
  const collapsed = render(renderFactoryResult("factory_overview", result(overview, JSON.stringify(overview)), {}, theme, hint));
  assert.equal(collapsed[0], "2 factories · 1 running · 3 tasks · [warning]1 overdue");
  assert.ok(collapsed.includes("[success]● *slop* [dim][local] running · 3 tasks · [warning]1 overdue"));
  assert.ok(collapsed.includes("  [muted]backlog 1 · build 2"));
  assert.ok(collapsed.includes("[dim]○ *docs* [dim][air] stopped · 0 tasks"));
  assert.equal(collapsed.at(-1), "[dim](ctrl+o to expand)");
  assert.ok(!collapsed.some((l) => l.includes("{")));
  const expanded = render(renderFactoryResult("factory_overview", result(overview), { expanded: true }, theme, hint));
  assert.ok(expanded.includes("  [muted]build (agent) · 2"));
  assert.ok(expanded.includes("    [accent]gh/13 Add search [dim](@alice)"));
  assert.ok(!expanded.some((l) => l.includes("expand")));

  const tasks = render(renderFactoryResult("factory_overview", result(slop.tasks), { expanded: true }, theme));
  assert.equal(tasks[0], "3 tasks · [warning]1 overdue");
  assert.ok(tasks.includes("    [accent]gh/12 Fix login [dim]([warning]overdue)"));
  assert.deepEqual(render(renderFactoryResult("factory_overview", result(costed()), {}, theme))[0], "1 factories · 1 running · 2 tasks · $0.75");
});

test("renderFactoryResult color-codes factory_deploy plans", () => {
  const plan = {
    surface: "local",
    items: [
      { action: "create", kind: "journal", name: "j" },
      { action: "update", kind: "tracker-stages", name: "gh", detail: "a,b" },
      { action: "delete", kind: "automation", name: "old" },
    ],
  };
  const planned = render(renderFactoryResult("factory_deploy", result({ applied: false, plan }, "surface local:"), {}, theme, hint));
  assert.deepEqual(planned, ["deploy [accent]planned · surface local · 1 create · 1 update · 1 delete", "[dim](ctrl+o to expand)"]);
  const expanded = render(renderFactoryResult("factory_deploy", result({ applied: true, plan }, "deployed"), { expanded: true }, theme));
  assert.deepEqual(expanded, [
    "deploy [success]applied · surface local · 1 create · 1 update · 1 delete",
    "  [success]+ create journal j",
    "  [warning]~ update tracker-stages gh [dim](a,b)",
    "  [error]- delete automation old",
  ]);
  const declined = render(renderFactoryResult("factory_deploy", result({ applied: false, plan }, "user declined the deploy"), {}, theme));
  assert.equal(declined[0], "deploy [warning]declined · surface local · 1 create · 1 update · 1 delete");
  const empty = render(renderFactoryResult("factory_deploy", result({ applied: false, plan: { surface: "air", items: [] } }), {}, theme, hint));
  assert.deepEqual(empty, ["deploy [accent]planned · surface air · nothing to change"]);
});

test("renderFactoryResult shows factory_lifecycle status, ticks, triggers and usage", () => {
  const status = render(renderFactoryResult("factory_lifecycle", result({ surface: "local", deployed: true, running: true, pid: 42, active_runs: 1 }), {}, theme));
  assert.deepEqual(status, ["[success]running (pid 42) · deployed · 1 active runs · surface local"]);

  const tick: TickResult = {
    event: { key: "k", kind: "poll" },
    facts: { task: { id: "12", tracker: "gh", title: "t", stage: "build" }, run: { node: "build", outcome: "done" } },
    traces: null,
    effects: [{ key: "e1", kind: "stage.set", target: { kind: "task", id: "12" }, args: { stage: "review" } }],
    applied: 1,
    dry_run: false,
  };
  const usage = { input: 1000, output: 200, cacheRead: 0, cacheWrite: 0, totalTokens: 1200, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0.04 } };
  const ran = render(renderFactoryResult("factory_lifecycle", { ...result(tick), usage }, {}, theme, hint));
  assert.deepEqual(ran, ["[success]applied 1/1 effects · [accent]gh/12 [build] [dim]· 1.2k tok · $0.04", "[dim](ctrl+o to expand)"]);
  const ranExpanded = render(renderFactoryResult("factory_lifecycle", result(tick), { expanded: true }, theme));
  assert.deepEqual(ranExpanded, [
    "[success]applied 1/1 effects · [accent]gh/12 [build]",
    '  [accent]stage.set [dim]task:12 {"stage":"review"}',
    "  [muted]run build → done",
  ]);
  assert.deepEqual(render(renderFactoryResult("factory_lifecycle", result(null, "nothing ran"), {}, theme)), ["[muted]nothing ran"]);

  const dry = render(renderFactoryResult("factory_lifecycle", result({ mode: "local", webhook: "push", tick: { ...tick, dry_run: true, applied: 0 } }), {}, theme));
  assert.equal(dry[0], "trigger push: [warning]dry-run 0/1 effects · [accent]gh/12 [build]");
  const queued = render(renderFactoryResult("factory_lifecycle", result({ mode: "local", webhook: "push", tick: null, queued: true }), {}, theme));
  assert.deepEqual(queued, ["trigger push: [muted]nothing ran", "  [warning]queued: the daemon applies it on its next pass"]);
  const remote = render(renderFactoryResult("factory_lifecycle", result({ mode: "remote", webhook: "push", status: 202, response: { ok: true } }), { expanded: true }, theme));
  assert.deepEqual(remote, ["trigger push: [success]HTTP 202", "  [dim]{", '  [dim]  "ok": true', "  [dim]}"]);
  const failed = render(renderFactoryResult("factory_lifecycle", result({ mode: "remote", webhook: "push", status: 500, response: "x" }), {}, theme));
  assert.deepEqual(failed, ["trigger push: [error]HTTP 500"]);

  const started = render(renderFactoryResult("factory_lifecycle", result({ action: "start", done: true, output: "started pid 42" }), { expanded: true }, theme));
  assert.deepEqual(started, ["start: [success]done", "  [toolOutput]started pid 42"]);
  const declined = render(renderFactoryResult("factory_lifecycle", result({ action: "undeploy", done: false }, "user declined the undeploy"), { expanded: true }, theme));
  assert.deepEqual(declined, ["undeploy: [warning]not done", "  [toolOutput]user declined the undeploy"]);
});

test("renderFactoryResult summarizes submit, open and handback", () => {
  const created = { created: [1, 2, 3, 4].map((n) => ({ tracker: "sqlite", id: String(n), title: `T${n}`, stage: "backlog" })) };
  const submitted = render(renderFactoryResult("factory_submit_task", result(created), {}, theme, hint));
  assert.equal(submitted[0], "[success]submitted 4 task(s)");
  assert.equal(submitted.length, 5, "three tasks and the expand hint");
  assert.equal(submitted[1], "  [accent]sqlite/1 [backlog] T1");
  assert.equal(render(renderFactoryResult("factory_submit_task", result(created), { expanded: true }, theme)).length, 5);
  const attached = render(renderFactoryResult("factory_submit_task", result({ id: "5", tracker: "gh", title: "Bug", stage: "ready" }), {}, theme));
  assert.deepEqual(attached, ["[success]attached [accent]gh/5 [ready] Bug"]);

  const opened = {
    factoryDir: "/f",
    factory: "slop",
    environment: "dev",
    tracker: "gh",
    taskId: "12",
    title: "Fix login",
    rootDir: "/r",
    workDir: "/r/w",
    repoDirs: [],
    branch: "task/12",
    outcomes: ["done", "blocked"],
    leaseId: "l",
    mode: "session",
    openedAt: "now",
  };
  const open = render(renderFactoryResult("factory_open_task", result(opened), {}, theme, hint));
  assert.deepEqual(open, ["[success]opened [accent]gh/12 Fix login", "  [muted]task/12 · /r/w", "[dim](ctrl+o to expand)"]);
  const openExpanded = render(renderFactoryResult("factory_open_task", result(opened), { expanded: true }, theme));
  assert.ok(openExpanded.includes("  outcomes: done, blocked"));

  const handback = render(
    renderFactoryResult("factory_handback_task", result({ released: true, pushed: true, head_sha: "abcdef1234", queued: true }, "handed back gh/12 with done"), {}, theme),
  );
  assert.deepEqual(handback, [
    "[success]handed back gh/12 with done",
    "  released · pushed abcdef1 · [warning]queued: the daemon applies the outcome on its next pass",
  ]);
});

test("renderFactoryResult summarizes factory_configure results", () => {
  const report = {
    factory: "slop",
    surface: "local",
    ok: false,
    findings: [{ level: "error", check: "tracker", message: "missing token", fix: "set GH_TOKEN" }],
  };
  assert.deepEqual(render(renderFactoryResult("factory_configure", result(report), {}, theme, hint)), [
    "slop [local]: [error]problems found · 1 findings",
    "[dim](ctrl+o to expand)",
  ]);
  assert.deepEqual(render(renderFactoryResult("factory_configure", result(report), { expanded: true }, theme)), [
    "slop [local]: [error]problems found · 1 findings",
    "  [error]error tracker: missing token[dim] → set GH_TOKEN",
  ]);
  const plugins = render(renderFactoryResult("factory_configure", result({ trackers: ["sqlite", { name: "github" }], surfaces: ["local"] }), { expanded: true }, theme));
  assert.deepEqual(plugins, ["plugins: 2 trackers · 1 surfaces", "  [muted]trackers: sqlite, github", "  [muted]surfaces: local"]);
  const registry = render(renderFactoryResult("factory_configure", result([{ name: "slop", dir: "/w/slop" }]), { expanded: true }, theme));
  assert.deepEqual(registry, ["1 registered factories", "  *slop* [dim]/w/slop"]);
  const init = render(renderFactoryResult("factory_configure", result({ output: "created\nnext: doctor" }, "created\nnext: doctor"), {}, theme, hint));
  assert.deepEqual(init, ["[toolOutput]created", "[dim](ctrl+o to expand)"]);
});
