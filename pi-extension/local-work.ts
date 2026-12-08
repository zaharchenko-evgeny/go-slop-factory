import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import type { FactoryClient } from "./client.ts";
import type { HandbackResult, TaskTarget } from "./types.ts";

export const LOCAL_TASK_ENTRY = "factory:local-task";

export type LocalTaskMode = "session" | "pane";

/** A task leased with `factory task open` that the user works on outside the engine loop. */
export interface ActiveLocalTask {
  factoryDir: string;
  factory: string;
  environment: string;
  tracker: string;
  taskId: string;
  title: string;
  url?: string;
  rootDir: string;
  workDir: string;
  repoDirs: string[];
  branch: string;
  eligibleNode?: string;
  outcomes: string[];
  leaseId: string;
  mode: LocalTaskMode;
  openedAt: string;
}

/** The session-wide holder shared by commands, tools and the before_agent_start hook. */
export interface LocalTaskStore {
  current?: ActiveLocalTask;
}

interface LocalTaskEntryData {
  task: ActiveLocalTask | null;
}

type SessionEntry = { type: string; customType?: string; data?: unknown };

/** The last `factory:local-task` entry on the branch wins; `{ task: null }` marks a handback. */
export function restoreActiveLocalTask(entries: readonly SessionEntry[]): ActiveLocalTask | undefined {
  let current: ActiveLocalTask | undefined;
  for (const entry of entries) {
    if (entry.type === "custom" && entry.customType === LOCAL_TASK_ENTRY) {
      current = (entry.data as LocalTaskEntryData | undefined)?.task ?? undefined;
    }
  }
  return current;
}

export function formatLocalTaskPrompt(task: ActiveLocalTask): string {
  const lines = [
    `## Factory task ${task.tracker}/${task.taskId} (worked locally)`,
    `You are working on "${task.title}" for factory ${task.factory}, environment ${task.environment}.`,
    `Work directory: ${task.workDir}`,
    `Branch: ${task.branch}`,
  ];
  if (task.repoDirs.length > 1) lines.push(`Repositories: ${task.repoDirs.join(", ")}`);
  if (task.eligibleNode) lines.push(`Workflow node: ${task.eligibleNode}`);
  if (task.outcomes.length > 0) lines.push(`Valid outcomes: ${task.outcomes.join(", ")}`);
  lines.push(
    "Make changes only inside the work directory and commit them on the branch above.",
    "When the work is done, tell the user to run `/factory handback` (or call factory_handback_task) with one of the valid outcomes.",
  );
  return lines.join("\n");
}

export function localTaskWidgetLines(task: ActiveLocalTask): string[] {
  const where = task.mode === "pane" ? "tmux pane" : "this session";
  return [
    `▶ local task ${task.tracker}/${task.taskId}: ${task.title} (${where})`,
    `  ${task.workDir} @ ${task.branch}${task.outcomes.length ? ` · outcomes: ${task.outcomes.join(", ")}` : ""}`,
  ];
}

function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`;
}

export interface LocalWorkDeps {
  pi: Pick<ExtensionAPI, "appendEntry" | "exec">;
  store: LocalTaskStore;
  env?: NodeJS.ProcessEnv;
}

/** Leases the task, records it in the session, and either injects it here or starts `pi` in a tmux pane. */
export async function openTaskLocally(
  deps: LocalWorkDeps,
  client: FactoryClient,
  ref: string,
  opts: TaskTarget & { mode: LocalTaskMode },
): Promise<ActiveLocalTask> {
  if (deps.store.current) {
    throw new Error(`local task ${deps.store.current.tracker}/${deps.store.current.taskId} is still open; hand it back first`);
  }
  const env = deps.env ?? process.env;
  if (opts.mode === "pane" && !env.TMUX) {
    throw new Error("pane mode needs tmux (TMUX is not set); use session mode or start pi inside tmux");
  }
  const opened = await client.openTask(ref, opts);
  const task: ActiveLocalTask = {
    factoryDir: client.dir,
    factory: opened.factory,
    environment: opened.environment,
    tracker: opened.task.tracker,
    taskId: opened.task.id,
    title: opened.task.title,
    url: opened.task.url || undefined,
    rootDir: opened.root_dir,
    workDir: opened.work_dir,
    repoDirs: opened.repo_dirs ? Object.values(opened.repo_dirs) : [],
    branch: opened.branch,
    eligibleNode: opened.eligible_node,
    outcomes: opened.outcomes ?? [],
    leaseId: opened.lease_id,
    mode: opts.mode,
    openedAt: new Date().toISOString(),
  };
  if (opts.mode === "pane") {
    const prompt = `${formatLocalTaskPrompt(task)}\n\nStart by reading the task and the code in the work directory.`;
    const result = await deps.pi.exec("tmux", ["split-window", "-h", "-c", task.workDir, `pi ${shellQuote(prompt)}`]);
    if (result.code !== 0) {
      await client.handbackTask(task.taskId, { env: task.environment, tracker: task.tracker, note: "pane failed to start" });
      throw new Error(`tmux split-window failed: ${result.stderr.trim()}`);
    }
  }
  deps.pi.appendEntry<LocalTaskEntryData>(LOCAL_TASK_ENTRY, { task });
  deps.store.current = task;
  return task;
}

/** Releases the lease (optionally reporting an outcome and pushing) and clears the session state. */
export async function handbackTask(
  deps: LocalWorkDeps,
  client: FactoryClient,
  opts: { outcome?: string; note?: string; push?: boolean } = {},
): Promise<{ task: ActiveLocalTask; result: HandbackResult }> {
  const task = deps.store.current;
  if (!task) throw new Error("no local factory task is open");
  if (opts.outcome && task.outcomes.length > 0 && !task.outcomes.includes(opts.outcome)) {
    throw new Error(`outcome "${opts.outcome}" is not one of: ${task.outcomes.join(", ")}`);
  }
  const result = await client.with({ dir: task.factoryDir }).handbackTask(task.taskId, {
    ...opts,
    env: task.environment,
    tracker: task.tracker,
  });
  deps.pi.appendEntry<LocalTaskEntryData>(LOCAL_TASK_ENTRY, { task: null });
  deps.store.current = undefined;
  return { task, result };
}

/** Shows the open local task above the editor, or clears the widget. */
export function renderLocalTaskWidget(ctx: ExtensionContext, store: LocalTaskStore): void {
  if (!ctx.hasUI) return;
  ctx.ui.setWidget("factory-local-task", store.current ? localTaskWidgetLines(store.current) : undefined);
}
