import assert from "node:assert/strict";
import { test } from "node:test";

import type { AutocompleteItem, AutocompleteProvider } from "@earendil-works/pi-tui";

import { createTaskAutocompleteProvider } from "./autocomplete.ts";
import type { FactoryClient } from "./client.ts";
import { diffOverviews, formatAgentWakeMessage, formatDeltaNotification } from "./events.ts";
import {
  checkLocalTaskToolCall,
  isPathInsideTask,
  localTaskWidgetLines,
  openTaskLocally,
  resolvePaneBackend,
  type ActiveLocalTask,
  type LocalWorkDeps,
} from "./local-work.ts";
import type { ExecResult, OpenedTask, Overview, TaskCard } from "./types.ts";

const opened: OpenedTask = {
  factory: "f",
  environment: "dev",
  task: { id: "12", tracker: "local", title: "Fix login", stage: "build" },
  root_dir: "/ws",
  work_dir: "/ws/12",
  repo_dirs: { app: "/ws/12/app" },
  branch: "task/12",
  outcomes: ["done"],
  lease_id: "lease-1",
};

function fakeClient() {
  const calls = { openTask: 0, handbacks: [] as { ref: string; opts: unknown }[] };
  const client = {
    dir: "/factory",
    async openTask() {
      calls.openTask++;
      return opened;
    },
    async handbackTask(ref: string, opts: unknown) {
      calls.handbacks.push({ ref, opts });
      return { released: true };
    },
  } as unknown as FactoryClient;
  return { client, calls };
}

function fakeDeps(extra: Partial<LocalWorkDeps> = {}) {
  const execs: { command: string; args: string[] }[] = [];
  const entries: unknown[] = [];
  let execResult: ExecResult = { stdout: "", stderr: "", code: 0 };
  const pi = {
    appendEntry(_type: string, data: unknown) {
      entries.push(data);
    },
    async exec(command: string, args: string[]) {
      execs.push({ command, args });
      return execResult;
    },
  } as unknown as LocalWorkDeps["pi"];
  const deps: LocalWorkDeps = { pi, store: {}, env: {}, ...extra };
  return { deps, execs, entries, setExecResult: (r: ExecResult) => (execResult = r) };
}

function subagentTool(result: Awaited<ReturnType<NonNullable<LocalWorkDeps["executeTool"]>>> | Error) {
  const calls: { name: string; args: Record<string, unknown> }[] = [];
  const executeTool: LocalWorkDeps["executeTool"] = async (name, args) => {
    calls.push({ name, args });
    if (result instanceof Error) throw result;
    return result;
  };
  return { executeTool, calls };
}

test("resolvePaneBackend prefers subagent_interactive, then tmux, else undefined", () => {
  const executeTool = async () => ({});
  assert.equal(resolvePaneBackend({ executeTool, availableTools: ["subagent_interactive"], env: { TMUX: "1" } }), "subagent_interactive");
  assert.equal(resolvePaneBackend({ executeTool, availableTools: ["read"], env: { TMUX: "1" } }), "tmux");
  assert.equal(resolvePaneBackend({ availableTools: ["subagent_interactive"], env: { TMUX: "1" } }), "tmux");
  assert.equal(resolvePaneBackend({ executeTool, availableTools: ["read"], env: {} }), undefined);
});

test("openTaskLocally pane mode launches subagent_interactive over tmux and stores its id", async () => {
  const tool = subagentTool({ content: [{ type: "text", text: "started" }], details: { id: "sa-7" } });
  const { deps, execs } = fakeDeps({ executeTool: tool.executeTool, availableTools: ["subagent_interactive"], env: { TMUX: "1" } });
  const { client } = fakeClient();
  const task = await openTaskLocally(deps, client, "12", { mode: "pane" });
  assert.equal(task.backend, "subagent_interactive");
  assert.equal(task.subagentId, "sa-7");
  assert.equal(execs.length, 0);
  assert.equal(tool.calls.length, 1);
  assert.equal(tool.calls[0]!.name, "subagent_interactive");
  assert.equal(tool.calls[0]!.args.cwd, "/ws/12");
  assert.equal(tool.calls[0]!.args.name, "factory-local-12");
  assert.equal(tool.calls[0]!.args.background, false);
  assert.match(String(tool.calls[0]!.args.task), /Factory task local\/12/);
  assert.equal(deps.store.current, task);
  assert.deepEqual(localTaskWidgetLines(task)[0], "▶ local task local/12: Fix login (subagent sa-7)");
});

test("openTaskLocally reads jobId when the subagent reports no id", async () => {
  const tool = subagentTool({ details: { jobId: "job-3" } });
  const { deps } = fakeDeps({ executeTool: tool.executeTool, availableTools: ["subagent_interactive"] });
  const task = await openTaskLocally(deps, fakeClient().client, "12", { mode: "pane" });
  assert.equal(task.subagentId, "job-3");
});

test("openTaskLocally hands the task back when subagent_interactive reports an error", async () => {
  const tool = subagentTool({ isError: true, content: [{ type: "text", text: "no slots" }] });
  const { deps, entries } = fakeDeps({ executeTool: tool.executeTool, availableTools: ["subagent_interactive"] });
  const { client, calls } = fakeClient();
  await assert.rejects(openTaskLocally(deps, client, "12", { mode: "pane" }), /no slots/);
  assert.deepEqual(calls.handbacks, [{ ref: "12", opts: { env: "dev", tracker: "local", note: "subagent failed to start" } }]);
  assert.equal(deps.store.current, undefined);
  assert.equal(entries.length, 0);
});

test("openTaskLocally hands the task back when subagent_interactive throws", async () => {
  const tool = subagentTool(new Error("tool crashed"));
  const { deps } = fakeDeps({ executeTool: tool.executeTool, availableTools: ["subagent_interactive"] });
  const { client, calls } = fakeClient();
  await assert.rejects(openTaskLocally(deps, client, "12", { mode: "pane" }), /tool crashed/);
  assert.equal(calls.handbacks.length, 1);
  assert.equal(deps.store.current, undefined);
});

test("openTaskLocally falls back to tmux when subagent_interactive is unavailable", async () => {
  const tool = subagentTool({});
  const { deps, execs } = fakeDeps({ executeTool: tool.executeTool, availableTools: ["read"], env: { TMUX: "1" } });
  const task = await openTaskLocally(deps, fakeClient().client, "12", { mode: "pane" });
  assert.equal(task.backend, "tmux");
  assert.equal(tool.calls.length, 0);
  assert.equal(execs.length, 1);
  assert.equal(execs[0]!.command, "tmux");
  assert.deepEqual(execs[0]!.args.slice(0, 4), ["split-window", "-h", "-c", "/ws/12"]);
  assert.match(execs[0]!.args[4]!, /^pi '/);
  assert.match(localTaskWidgetLines(task)[0]!, /\(tmux pane\)$/);
});

test("openTaskLocally hands back when the tmux pane fails", async () => {
  const { deps, setExecResult } = fakeDeps({ env: { TMUX: "1" } });
  setExecResult({ stdout: "", stderr: "no server\n", code: 1 });
  const { client, calls } = fakeClient();
  await assert.rejects(openTaskLocally(deps, client, "12", { mode: "pane" }), /tmux split-window failed: no server/);
  assert.equal((calls.handbacks[0]!.opts as { note: string }).note, "pane failed to start");
});

test("openTaskLocally pane mode fails before leasing when no backend exists", async () => {
  const { deps } = fakeDeps({ env: {} });
  const { client, calls } = fakeClient();
  await assert.rejects(openTaskLocally(deps, client, "12", { mode: "pane" }), /pane mode needs subagent_interactive or tmux/);
  assert.equal(calls.openTask, 0);
});

test("openTaskLocally session mode records the session backend", async () => {
  const { deps, execs } = fakeDeps();
  const task = await openTaskLocally(deps, fakeClient().client, "12", { mode: "session" });
  assert.equal(task.backend, "session");
  assert.equal(execs.length, 0);
  assert.match(localTaskWidgetLines(task)[0]!, /\(this session\)$/);
});

test("localTaskWidgetLines treats a restored pane task without backend as tmux", () => {
  const task = { ...sessionTask(), mode: "pane" as const, backend: undefined };
  assert.match(localTaskWidgetLines(task)[0]!, /\(tmux pane\)$/);
});

function sessionTask(): ActiveLocalTask {
  return {
    factoryDir: "/factory",
    factory: "f",
    environment: "dev",
    tracker: "local",
    taskId: "12",
    title: "Fix login",
    rootDir: "/ws",
    workDir: "/ws/12",
    repoDirs: ["/ws/12/app"],
    branch: "task/12",
    outcomes: [],
    leaseId: "l",
    mode: "session",
    backend: "session",
    openedAt: "2026-01-01T00:00:00Z",
  };
}

test("isPathInsideTask accepts the work dir, root dir and relative paths, and rejects sibling prefixes", () => {
  const task = { ...sessionTask(), rootDir: "/ws/12" };
  assert.equal(isPathInsideTask(task, "/ws/12", "/"), true);
  assert.equal(isPathInsideTask(task, "/ws/12/src/a.ts", "/"), true);
  assert.equal(isPathInsideTask(task, "src/a.ts", "/ws/12"), true);
  assert.equal(isPathInsideTask(task, "../12-other/foo.ts", "/ws/12"), false);
  assert.equal(isPathInsideTask(task, "/ws/12-other/foo.ts", "/"), false);
  assert.equal(isPathInsideTask(task, "/etc/passwd", "/ws/12"), false);
  assert.equal(isPathInsideTask(sessionTask(), "/ws/shared.txt", "/"), true, "rootDir counts as inside");
});

test("checkLocalTaskToolCall flags write/edit outside the task in session mode only", () => {
  const task = { ...sessionTask(), rootDir: "/ws/12" };
  assert.deepEqual(checkLocalTaskToolCall(task, "write", { path: "/ws/12-other/foo.ts" }, "/ws/12"), {
    outside: true,
    targetPath: "/ws/12-other/foo.ts",
    allowedRoots: ["/ws/12", "/ws/12/app"],
  });
  assert.deepEqual(checkLocalTaskToolCall(task, "edit", { path: "../x.ts" }, "/ws/12"), {
    outside: true,
    targetPath: "/ws/x.ts",
    allowedRoots: ["/ws/12", "/ws/12/app"],
  });
  assert.deepEqual(checkLocalTaskToolCall(task, "edit", { path: "src/a.ts" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall(task, "read", { path: "/etc/passwd" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall(task, "bash", { command: "rm -rf /" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall({ ...task, mode: "pane" }, "write", { path: "/etc/x" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall(undefined, "write", { path: "/etc/x" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall(task, "write", { path: "" }, "/ws/12"), { outside: false });
  assert.deepEqual(checkLocalTaskToolCall(task, "write", undefined, "/ws/12"), { outside: false });
});

function card(id: string, extra: Partial<TaskCard> = {}): TaskCard {
  return { tracker: "local", id, environment: "dev", title: `Task ${id}`, stage: "build", labels: null, stage_age_minutes: 0, overdue: false, ...extra };
}

function overview(cards: TaskCard[], extra: { error?: string; taskErrors?: string[] } = {}): Overview {
  return {
    generated_at: "now",
    factories: [
      {
        name: "f",
        dir: "/f",
        surface: "local",
        status: { surface: "local", deployed: true, running: true, active_runs: 0 },
        tasks: { stages: [{ stage: "build", kind: "agent", tasks: cards }], total: cards.length, overdue: 0, errors: extra.taskErrors ?? null },
        error: extra.error,
      },
    ],
  };
}

test("diffOverviews yields nothing on the first poll or an unchanged overview", () => {
  const ov = overview([card("1", { overdue: true })], { error: "boom", taskErrors: ["tracker down"] });
  assert.deepEqual(diffOverviews(undefined, ov), []);
  assert.deepEqual(diffOverviews(ov, structuredClone(ov)), []);
});

test("diffOverviews reports new errors, newly overdue tasks and stage transitions", () => {
  const prev = overview([card("1"), card("2", { overdue: true }), card("3")], { taskErrors: ["old"] });
  const next = overview(
    [card("1", { overdue: true }), card("2", { overdue: true }), card("3", { stage: "review" }), card("4", { overdue: true })],
    { error: "boom", taskErrors: ["old", "tracker down"] },
  );
  assert.deepEqual(diffOverviews(prev, next), [
    { kind: "factory_error", factory: "f", error: "boom" },
    { kind: "factory_error", factory: "f", error: "tracker down" },
    { kind: "task_overdue", factory: "f", tracker: "local", id: "1", title: "Task 1", stage: "build" },
    { kind: "task_stage_changed", factory: "f", tracker: "local", id: "3", title: "Task 3", from: "build", to: "review" },
    { kind: "task_overdue", factory: "f", tracker: "local", id: "4", title: "Task 4", stage: "build" },
  ]);
});

test("diffOverviews reports a changed factory error", () => {
  assert.deepEqual(diffOverviews(overview([], { error: "a" }), overview([], { error: "b" })), [
    { kind: "factory_error", factory: "f", error: "b" },
  ]);
});

test("diffOverviews reports needs_reply and task_finished, and skips finished on factory errors", () => {
  const prev = overview([card("1"), card("2", { stage: "in-dev" })]);
  const next = overview([card("1", { stage: "needs-answers", needs_reply: true })]);
  assert.deepEqual(diffOverviews(prev, next), [
    { kind: "task_needs_reply", factory: "f", dir: "/f", tracker: "local", id: "1", title: "Task 1", stage: "needs-answers", environment: "dev" },
    { kind: "task_stage_changed", factory: "f", tracker: "local", id: "1", title: "Task 1", from: "build", to: "needs-answers" },
    { kind: "task_finished", factory: "f", dir: "/f", tracker: "local", id: "2", title: "Task 2", from: "in-dev", environment: "dev" },
  ]);

  // A tracker error emptying the stage list must not look like finished tasks.
  const errored = diffOverviews(prev, overview([], { taskErrors: ["tracker offline"] }));
  assert.deepEqual(errored, [{ kind: "factory_error", factory: "f", error: "tracker offline" }]);
});

test("formatAgentWakeMessage wakes only on actionable deltas", () => {
  assert.equal(formatAgentWakeMessage([]), undefined);
  assert.equal(
    formatAgentWakeMessage([{ kind: "task_stage_changed", factory: "f", tracker: "local", id: "1", title: "T", from: "a", to: "b" }]),
    undefined,
  );
  const wake = formatAgentWakeMessage([
    { kind: "task_needs_reply", factory: "f", dir: "/f", tracker: "local", id: "1", title: "Need input", stage: "needs-answers", environment: "dev" },
    { kind: "task_finished", factory: "f", dir: "/f", tracker: "local", id: "2", title: "Done", from: "in-review", environment: "dev" },
  ]);
  assert.match(wake ?? "", /NEEDS REPLY: f \(dir=\/f\) local:1 \[needs-answers\] Need input/);
  assert.match(wake ?? "", /FINISHED: f \(dir=\/f\) local:2 \(left in-review\) Done/);
});

test("formatDeltaNotification picks the level and caps at five lines", () => {
  assert.equal(formatDeltaNotification([]), undefined);
  const stage = (id: string) => ({ kind: "task_stage_changed" as const, factory: "f", tracker: "local", id, title: "T", from: "a", to: "b" });
  assert.deepEqual(formatDeltaNotification([stage("1")]), { message: "f: local/1 a → b: T", level: "info" });
  const many = formatDeltaNotification([{ kind: "factory_error", factory: "f", error: "boom" }, ...["1", "2", "3", "4", "5", "6"].map(stage)]);
  assert.equal(many?.level, "warning");
  const lines = many!.message.split("\n");
  assert.equal(lines.length, 6);
  assert.equal(lines[0], "f: error: boom");
  assert.equal(lines[5], "… +2 more");
});

function baseProvider() {
  const calls: string[] = [];
  const base: AutocompleteProvider = {
    async getSuggestions() {
      calls.push("getSuggestions");
      return { items: [{ value: "base", label: "base" }], prefix: "@" };
    },
    applyCompletion(lines, cursorLine, cursorCol) {
      calls.push("applyCompletion");
      return { lines, cursorLine, cursorCol };
    },
    shouldTriggerFileCompletion() {
      calls.push("shouldTriggerFileCompletion");
      return false;
    },
  };
  return { base, calls };
}

const signal = new AbortController().signal;

test("task autocomplete matches # queries by id, title and stage", async () => {
  const ov = overview([card("12", { title: "Fix login" }), card("34", { title: "Docs", stage: "review" })]);
  const provider = createTaskAutocompleteProvider(() => ov)(baseProvider().base);
  assert.deepEqual(provider.triggerCharacters, ["#"]);
  const byId = await provider.getSuggestions(["see #12"], 0, 7, { signal });
  assert.deepEqual(byId, {
    prefix: "#12",
    items: [{ value: "local/12", label: "#12 (local)", description: "[build] Fix login" }],
  });
  const byTitle = await provider.getSuggestions(["#LOGIN"], 0, 6, { signal });
  assert.deepEqual(byTitle?.items.map((i) => i.value), ["local/12"]);
  const byStage = await provider.getSuggestions(["x\t#revi"], 0, 7, { signal });
  assert.deepEqual(byStage?.items.map((i) => i.value), ["local/34"]);
  const all = await provider.getSuggestions(["#"], 0, 1, { signal });
  assert.equal(all?.items.length, 2);
  assert.equal(all?.prefix, "#");
});

test("task autocomplete delegates when there is no # token or no tasks", async () => {
  const { base, calls } = baseProvider();
  const withTasks = createTaskAutocompleteProvider(() => overview([card("12")]))(base);
  assert.equal((await withTasks.getSuggestions(["@file"], 0, 5, { signal }))?.prefix, "@");
  assert.equal((await withTasks.getSuggestions(["a#12"], 0, 4, { signal }))?.prefix, "@", "# must start a token");
  const empty = createTaskAutocompleteProvider(() => undefined)(base);
  assert.equal((await empty.getSuggestions(["#12"], 0, 3, { signal }))?.prefix, "@");
  assert.equal(withTasks.shouldTriggerFileCompletion?.(["x"], 0, 1), false);
  assert.deepEqual(calls, ["getSuggestions", "getSuggestions", "getSuggestions", "shouldTriggerFileCompletion"]);
  const noHook = createTaskAutocompleteProvider(() => undefined)({ ...base, shouldTriggerFileCompletion: undefined });
  assert.equal(noHook.shouldTriggerFileCompletion?.(["x"], 0, 1), true);
});

test("task autocomplete applyCompletion replaces the # prefix and moves the cursor", () => {
  const { base, calls } = baseProvider();
  const provider = createTaskAutocompleteProvider(() => undefined)(base);
  const item: AutocompleteItem = { value: "local/12", label: "#12 (local)" };
  assert.deepEqual(provider.applyCompletion(["first", "see #1 now"], 1, 6, item, "#1"), {
    lines: ["first", "see local/12 now"],
    cursorLine: 1,
    cursorCol: 12,
  });
  provider.applyCompletion(["@x"], 0, 2, item, "@x");
  assert.deepEqual(calls, ["applyCompletion"]);
});
