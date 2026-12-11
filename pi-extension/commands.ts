import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { openFactoryBoard, type BoardAction } from "./board.ts";
import type { FactoryClient } from "./client.ts";
import { handbackTask, openTaskLocally, resolvePaneBackend, type LocalTaskMode, type LocalTaskStore, type LocalWorkDeps } from "./local-work.ts";
import type { CreatedTask, DeployPlan, DoctorReport, FactoryStatus, Overview, TaskSubmission, TickResult, TriggerResult } from "./types.ts";

export const SETTINGS_ENTRY = "factory:settings";

/** Session settings persisted with pi.appendEntry; `surface` overrides the factory's configured surface and `watching` enables background polling in this session. */
export interface FactorySettings {
  surface?: string;
  watching?: boolean;
  /** Registered factories the watcher polls; undefined means every registered factory. */
  factories?: string[];
}

/** What commands, tools and the board share for one session. */
export interface FactoryRuntime {
  pi: ExtensionAPI;
  store: LocalTaskStore;
  settings: FactorySettings;
  client(dir: string): FactoryClient;
  /** Fetches the multi-factory overview and updates the status bar and widget (when watching is enabled). */
  refresh(ctx: ExtensionContext): Promise<Overview | undefined>;
  /** Enables or disables background overview polling, widgets, and wake messages for this session; `factories` narrows the poll to those registered factories (empty or omitted polls all). */
  setWatching(ctx: ExtensionContext, enabled: boolean, factories?: string[]): void;
  /** Updates the local task widget, the status bar and the working message. */
  renderLocal(ctx: ExtensionContext): void;
}

/** Local-work dependencies; `executeTool` and `tools` exist only on Pi's tool context, not on command contexts. */
export function localWorkDeps(rt: FactoryRuntime, ctx: ExtensionContext): LocalWorkDeps {
  const deps: LocalWorkDeps = { pi: rt.pi, store: rt.store };
  const toolCtx = ctx as ExtensionContext & { executeTool?: unknown; tools?: unknown };
  const executeTool = toolCtx.executeTool;
  if (typeof executeTool === "function") {
    deps.executeTool = (name, args) => executeTool.call(ctx, name, args);
  }
  if (Array.isArray(toolCtx.tools)) {
    deps.availableTools = toolCtx.tools
      .map((t: unknown) => (typeof t === "string" ? t : (t as { name?: unknown } | null)?.name))
      .filter((name): name is string => typeof name === "string");
  }
  return deps;
}

export const FACTORY_SUBCOMMANDS: Record<string, string> = {
  board: "Multi-factory progress board (default)",
  watch: "Start or stop background monitoring in this session: [on|off] [<factory>...]",
  unwatch: "Stop background monitoring and hide the factory widget in this session",
  setup: "Create a new factory definition (factory init)",
  config: "Doctor, surface (local/air) and overview registry",
  deploy: "Preview the deploy plan and apply it after confirmation",
  submit: "Submit tasks: [title] [--body B] [--stage S] [--env E] [--tracker T] [--labels a,b] | --ref R",
  start: "Start the factory loop or enable automations",
  stop: "Stop the factory loop [--now]",
  restart: "Stop and restart the factory loop [--now]",
  show: "Show one task's details, comments, and runs: <ref> [--env E] [--tracker T]",
  reply: "Reply to a task waiting for answers: <ref> <message> [--env E] [--tracker T]",
  open: "Open a task locally: <ref> [--pane] [--env E] [--tracker T]",
  handback: "Hand the local task back: [--outcome O] [--note N] [--push]",
  status: "Deployed/running state of this factory",
  run: "Run one task once: <ref> [--step] [--dry-run] [--env E] [--tracker T]",
  trigger: "Fire a configured webhook: <name> [--payload JSON] [--url U] [--dry-run]",
};

const BOOLEAN_FLAGS = new Set(["pane", "push", "now", "purge", "step", "dry-run"]);

export interface ParsedArgs {
  positional: string[];
  flags: Record<string, string | true>;
}

/** Splits `/factory` arguments with shell-like quotes; `--name value`, `--name=value` and boolean flags. */
export function parseCommandArgs(input: string): ParsedArgs {
  const tokens = [...input.matchAll(/"([^"]*)"|'([^']*)'|(\S+)/g)].map((m) => m[1] ?? m[2] ?? m[3]);
  const parsed: ParsedArgs = { positional: [], flags: {} };
  for (let i = 0; i < tokens.length; i++) {
    const token = tokens[i];
    if (!token.startsWith("--")) {
      parsed.positional.push(token);
      continue;
    }
    const [name, inline] = token.slice(2).split(/=(.*)/s, 2);
    if (inline !== undefined) parsed.flags[name] = inline;
    else if (BOOLEAN_FLAGS.has(name) || i + 1 >= tokens.length || tokens[i + 1].startsWith("--")) parsed.flags[name] = true;
    else parsed.flags[name] = tokens[++i];
  }
  return parsed;
}

function str(value: string | true | undefined): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function formatCreated(created: CreatedTask[]): string {
  return created.map((t) => `${t.tracker}/${t.id} [${t.stage}] ${t.title}${t.url ? ` ${t.url}` : ""}`).join("\n");
}

export function formatDeployPlan(plan: DeployPlan): string {
  if (plan.items.length === 0) return `surface ${plan.surface}: nothing to change`;
  return [`surface ${plan.surface}:`, ...plan.items.map((i) => `  ${i.action} ${i.kind} ${i.name}${i.detail ? ` (${i.detail})` : ""}`)].join("\n");
}

export function formatDoctor(report: DoctorReport): string {
  const head = `${report.factory} [${report.surface}]: ${report.ok ? "ok" : "problems found"}`;
  const findings = report.findings ?? [];
  return [head, ...findings.map((f) => `  ${f.level} ${f.check}: ${f.message}${f.fix ? ` → ${f.fix}` : ""}`)].join("\n");
}

export function formatStatus(status: FactoryStatus): string {
  const running = status.running ? `running${status.pid ? ` (pid ${status.pid})` : ""}` : "not running";
  return `surface ${status.surface} · ${status.deployed ? "deployed" : "not deployed"} · ${running} · ${status.active_runs} active runs${status.detail ? ` · ${status.detail}` : ""}`;
}

/** One line per effect. */
export function formatTick(res: TickResult | null): string {
  if (!res) return "nothing ran";
  const effects = res.effects ?? [];
  const task = res.facts?.task;
  const head = `${res.dry_run ? "dry-run" : "applied"} ${res.applied ?? 0}/${effects.length} effects${task?.id ? ` · ${task.tracker}/${task.id} [${task.stage}]` : ""}`;
  return [head, ...effects.map((e) => `  ${e.kind}${e.args ? ` ${JSON.stringify(e.args)}` : ""}`)].join("\n");
}

/** A local trigger shows its tick; a remote one shows the receiver's HTTP status and reply. */
export function formatTrigger(res: TriggerResult): string {
  if (res.mode === "local") return formatTick(res.tick);
  return `${res.webhook}: HTTP ${res.status}\n${JSON.stringify(res.response, null, 2)}`;
}

/** Parses the multi-task editor format: one task per line, `Title | optional body`. */
export function parseTaskLines(text: string): TaskSubmission[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith("#"))
    .map((line) => {
      const [title, ...body] = line.split("|");
      const task: TaskSubmission = { title: title.trim() };
      if (body.length) task.body = body.join("|").trim();
      return task;
    });
}

function namesOf(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map((v) => (typeof v === "string" ? v : String((v as { name?: unknown })?.name ?? ""))).filter(Boolean);
}

async function submitInteractive(ctx: ExtensionContext, client: FactoryClient): Promise<string | undefined> {
  const choice = await ctx.ui.select("Submit to the factory", ["One task", "Several tasks", "Attach an existing tracker ticket"]);
  if (choice === "Attach an existing tracker ticket") {
    const ref = await ctx.ui.input("Ticket reference", "e.g. 123 or PROJ-45");
    if (!ref) return undefined;
    const task = await client.attachTask(ref);
    return `attached ${task.tracker}/${task.id} [${task.stage}] ${task.title}`;
  }
  let tasks: TaskSubmission[] = [];
  if (choice === "One task") {
    const title = await ctx.ui.input("Task title", "");
    if (!title) return undefined;
    const body = await ctx.ui.editor("Task description (optional)", "");
    tasks = [{ title, body: body?.trim() || undefined }];
  } else if (choice === "Several tasks") {
    const text = await ctx.ui.editor("One task per line: Title | optional body", "");
    tasks = parseTaskLines(text ?? "");
  }
  if (tasks.length === 0) return undefined;
  const result = await client.submitTasks(tasks);
  return `submitted ${result.created.length} task(s):\n${formatCreated(result.created)}`;
}

async function chooseLocalMode(rt: FactoryRuntime, ctx: ExtensionContext, requested: boolean): Promise<LocalTaskMode> {
  if (requested) return "pane";
  const backend = resolvePaneBackend(localWorkDeps(rt, ctx));
  if (!backend || !ctx.hasUI) return "session";
  const paneLabel = backend === "subagent_interactive" ? "In a new subagent pane" : "In a new tmux pane";
  const choice = await ctx.ui.select("Work on the task", ["In this session", paneLabel]);
  return choice === paneLabel ? "pane" : "session";
}

async function runBoardAction(rt: FactoryRuntime, ctx: ExtensionContext, action: BoardAction): Promise<string | undefined> {
  const client = rt.client(action.factory.dir);
  switch (action.kind) {
    case "start":
      await client.start();
      return `${action.factory.name}: started`;
    case "stop":
      await client.stop();
      return `${action.factory.name}: stopped`;
    case "submit":
      return submitInteractive(ctx, client);
    case "open": {
      const mode = await chooseLocalMode(rt, ctx, false);
      const task = await openTaskLocally(localWorkDeps(rt, ctx), client, action.task.id, {
        env: action.task.environment,
        tracker: action.task.tracker,
        mode,
      });
      rt.pi.events?.emit("factory:task-opened", task);
      rt.renderLocal(ctx);
      return `opened ${task.tracker}/${task.taskId} in ${task.workDir} (${task.branch})`;
    }
  }
}

export async function openBoard(rt: FactoryRuntime, ctx: ExtensionContext): Promise<void> {
  await openFactoryBoard(ctx, {
    initial: await rt.refresh(ctx),
    load: async () => (await rt.refresh(ctx)) ?? (await rt.client(ctx.cwd).overview()),
    onAction: (action) => runBoardAction(rt, ctx, action),
    showTask: (factory, task) => rt.client(factory.dir).showTask(task.id, { env: task.environment, tracker: task.tracker }),
  });
}

async function configure(rt: FactoryRuntime, ctx: ExtensionContext, client: FactoryClient): Promise<void> {
  const surfaceLabel = `Surface: ${rt.settings.surface ?? "factory default"} (change)`;
  const choice = await ctx.ui.select("Factory config", [
    "Run doctor",
    surfaceLabel,
    "Add this directory to the overview",
    "Remove a factory from the overview",
  ]);
  if (choice === "Run doctor") {
    const report = await client.doctor();
    ctx.ui.notify(formatDoctor(report), report.ok ? "info" : "warning");
  } else if (choice === surfaceLabel) {
    const surface = await ctx.ui.select("Surface for this session", ["local", "air", "factory default"]);
    if (!surface) return;
    rt.settings.surface = surface === "factory default" ? undefined : surface;
    rt.pi.appendEntry<FactorySettings>(SETTINGS_ENTRY, { ...rt.settings });
    const report = await rt.client(ctx.cwd).doctor();
    ctx.ui.notify(`surface: ${surface}\n${formatDoctor(report)}`, report.ok ? "info" : "warning");
  } else if (choice === "Add this directory to the overview") {
    ctx.ui.notify((await client.registryAdd(client.dir)) || `registered ${client.dir}`, "info");
    await rt.refresh(ctx);
  } else if (choice === "Remove a factory from the overview") {
    const overview = await rt.refresh(ctx);
    const name = await ctx.ui.select("Remove from overview", (overview?.factories ?? []).map((f) => f.name));
    if (!name) return;
    ctx.ui.notify((await client.registryRemove(name)) || `removed ${name}`, "info");
    await rt.refresh(ctx);
  }
}

async function setup(rt: FactoryRuntime, ctx: ExtensionContext, client: FactoryClient, args: ParsedArgs): Promise<void> {
  const name = args.positional[0] ?? (await ctx.ui.input("Factory name", "my-factory"));
  if (!name) return;
  const plugins = await client.plugins();
  const trackers = namesOf(plugins.trackers);
  const surfaces = namesOf(plugins.surfaces);
  const tracker = str(args.flags.tracker) ?? (await ctx.ui.select("Tracker", trackers.length ? trackers : ["sqlite", "markdown"]));
  if (!tracker) return;
  const surface = str(args.flags.surface) ?? (await ctx.ui.select("Surface", surfaces.length ? surfaces : ["local", "air"]));
  if (!surface) return;
  const template = (str(args.flags.template) ?? (await ctx.ui.select("Template", ["minimal", "multi-repo"]))) as
    | "minimal"
    | "multi-repo"
    | undefined;
  if (!template) return;
  const output = await client.init(name, { tracker, surface, template });
  ctx.ui.notify(`${output || `created factory ${name}`}\nNext: /factory config → Run doctor, then /factory deploy`, "info");
}

async function runSubcommand(rt: FactoryRuntime, sub: string, args: ParsedArgs, ctx: ExtensionContext): Promise<void> {
  const client = rt.client(str(args.flags.dir) ?? ctx.cwd);
  const target = { env: str(args.flags.env), tracker: str(args.flags.tracker) };
  switch (sub) {
    case "board":
      return openBoard(rt, ctx);
    case "watch": {
      const arg = (args.positional[0] ?? "on").toLowerCase();
      if (arg === "off" || arg === "stop") {
        rt.setWatching(ctx, false);
        ctx.ui.notify("factory monitoring stopped for this session", "info");
        return;
      }
      const factories = args.positional.filter((name) => name.toLowerCase() !== "on");
      rt.setWatching(ctx, true, factories);
      ctx.ui.notify(factories.length ? `factory monitoring started for ${factories.join(", ")}` : "factory monitoring started for this session", "info");
      return;
    }
    case "unwatch":
      rt.setWatching(ctx, false);
      ctx.ui.notify("factory monitoring stopped for this session", "info");
      return;
    case "setup":
      return setup(rt, ctx, client, args);
    case "config":
      return configure(rt, ctx, client);
    case "deploy": {
      const plan = await client.deploy({ plan: true });
      if (plan.items.length === 0) return ctx.ui.notify(formatDeployPlan(plan), "info");
      if (!(await ctx.ui.confirm("Apply deploy plan?", formatDeployPlan(plan)))) return;
      ctx.ui.notify(`deployed\n${formatDeployPlan(await client.deploy({ plan: false }))}`, "info");
      return;
    }
    case "submit": {
      const ref = str(args.flags.ref);
      const stage = str(args.flags.stage);
      if (ref) {
        const task = await client.attachTask(ref, { ...target, stage });
        ctx.ui.notify(`attached ${task.tracker}/${task.id} [${task.stage}] ${task.title}`, "info");
      } else if (args.positional.length) {
        const labels = str(args.flags.labels)?.split(",").map((l) => l.trim()).filter(Boolean);
        const task: TaskSubmission = { title: args.positional.join(" "), body: str(args.flags.body), labels };
        const result = await client.submitTasks([task], { ...target, stage });
        ctx.ui.notify(`submitted:\n${formatCreated(result.created)}`, "info");
      } else {
        const message = await submitInteractive(ctx, client);
        if (message) ctx.ui.notify(message, "info");
      }
      await rt.refresh(ctx);
      return;
    }
    case "start":
      ctx.ui.notify((await client.start()) || "factory started", "info");
      await rt.refresh(ctx);
      return;
    case "stop":
      ctx.ui.notify((await client.stop({ now: args.flags.now === true })) || "factory stopped", "info");
      await rt.refresh(ctx);
      return;
    case "restart":
      ctx.ui.notify((await client.restart({ now: args.flags.now === true })) || "factory restarted", "info");
      await rt.refresh(ctx);
      return;
    case "show": {
      const ref = args.positional[0] ?? (await ctx.ui.input("Task reference", ""));
      if (!ref) return;
      const detail = await client.showTask(ref, target);
      const runs = detail.runs?.length ?? 0;
      const comments = detail.comments?.length ?? 0;
      ctx.ui.notify(`${detail.task.tracker}/${detail.task.id} [${detail.task.stage}] ${detail.task.title} · ${runs} runs · ${comments} comments`, "info");
      return;
    }
    case "reply": {
      const ref = args.positional[0] ?? (await ctx.ui.input("Task reference to reply to", ""));
      if (!ref) return;
      const message = args.positional.slice(1).join(" ").trim() || (await ctx.ui.input(`Reply to ${ref}`, ""))?.trim();
      if (!message) return;
      const res = await client.replyTask(ref, message, { ...target, author: str(args.flags.author) });
      ctx.ui.notify(`replied ${res.tracker}/${res.id} (${res.queued ? "queued" : "applied"})`, "info");
      await rt.refresh(ctx);
      return;
    }
    case "open": {
      const ref = args.positional[0] ?? (await ctx.ui.input("Task reference to open locally", ""));
      if (!ref) return;
      const mode = await chooseLocalMode(rt, ctx, args.flags.pane === true);
      const task = await openTaskLocally(localWorkDeps(rt, ctx), client, ref, { ...target, mode });
      rt.pi.events?.emit("factory:task-opened", task);
      rt.renderLocal(ctx);
      ctx.ui.notify(`opened ${task.tracker}/${task.taskId} in ${task.workDir} on ${task.branch} (${mode})`, "info");
      return;
    }
    case "handback": {
      const outcomes = rt.store.current?.outcomes ?? [];
      const outcome = str(args.flags.outcome) ?? (outcomes.length ? await ctx.ui.select("Outcome", outcomes) : undefined);
      if (outcomes.length && !outcome) return;
      const { task, result } = await handbackTask(localWorkDeps(rt, ctx), client, {
        outcome,
        note: str(args.flags.note),
        push: args.flags.push === true,
      });
      rt.pi.events?.emit("factory:task-handed-back", { task, result });
      rt.renderLocal(ctx);
      const pushed = result.pushed ? ` · pushed ${result.head_sha ?? ""}`.trimEnd() : "";
      ctx.ui.notify(`handed back ${task.tracker}/${task.taskId}${outcome ? ` with ${outcome}` : ""}${pushed}`, "info");
      await rt.refresh(ctx);
      return;
    }
    case "status": {
      const status = await client.status();
      const local = rt.store.current ? `\nlocal task ${rt.store.current.tracker}/${rt.store.current.taskId} in ${rt.store.current.workDir}` : "";
      ctx.ui.notify(`${formatStatus(status)}${local}`, "info");
      return;
    }
    case "run": {
      const ref = args.positional[0] ?? (await ctx.ui.input("Task reference to run", ""));
      if (!ref) return;
      const dryRun = args.flags["dry-run"] === true;
      ctx.ui.notify(formatTick(await client.runTask(ref, { ...target, step: args.flags.step === true, dryRun })), "info");
      if (!dryRun) await rt.refresh(ctx);
      return;
    }
    case "trigger": {
      const name = args.positional[0];
      if (!name) return ctx.ui.notify("usage: /factory trigger <name> [--payload JSON] [--url U] [--dry-run]", "warning");
      const payload = str(args.flags.payload);
      const fired = await client.triggerWebhook(name, {
        payload: payload === undefined ? undefined : JSON.parse(payload),
        url: str(args.flags.url),
        env: target.env,
        dryRun: args.flags["dry-run"] === true,
      });
      ctx.ui.notify(formatTrigger(fired), "info");
      return;
    }
    default:
      ctx.ui.notify(`unknown subcommand "${sub}"; one of: ${Object.keys(FACTORY_SUBCOMMANDS).join(", ")}`, "warning");
  }
}

export function registerFactoryCommand(rt: FactoryRuntime): void {
  rt.pi.registerCommand("factory", {
    description: "go-slop-factory: board, watch, unwatch, setup, config, deploy, submit, start, stop, restart, show, reply, open, handback, status, run, trigger",
    getArgumentCompletions: (prefix: string) => {
      if (prefix.includes(" ")) return null;
      const items = Object.entries(FACTORY_SUBCOMMANDS)
        .filter(([name]) => name.startsWith(prefix))
        .map(([name, description]) => ({ value: name, label: name, description }));
      return items.length ? items : null;
    },
    handler: async (input, ctx) => {
      const args = parseCommandArgs(input ?? "");
      const sub = args.positional.shift() ?? "board";
      try {
        await runSubcommand(rt, sub, args, ctx);
      } catch (error) {
        ctx.ui.notify(errorText(error), "error");
      }
    },
  });
}
