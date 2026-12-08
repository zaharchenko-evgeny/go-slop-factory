import * as path from "node:path";

import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import type { FactoryClient } from "./client.ts";
import type { HandbackResult, TaskTarget } from "./types.ts";

export const LOCAL_TASK_ENTRY = "factory:local-task";

export type LocalTaskMode = "session" | "pane";

export type LocalTaskBackend = "session" | "subagent_interactive" | "tmux";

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
  backend?: LocalTaskBackend;
  subagentId?: string;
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
  const where =
    task.backend === "subagent_interactive"
      ? task.subagentId
        ? `subagent ${task.subagentId}`
        : "subagent"
      : task.backend === "tmux" || (task.mode === "pane" && !task.backend)
        ? "tmux pane"
        : "this session";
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
  executeTool?: (
    name: string,
    args: Record<string, unknown>,
  ) => Promise<{ content?: { type: string; text?: string }[]; details?: unknown; isError?: boolean }>;
  availableTools?: readonly string[];
}

export function resolvePaneBackend(
  deps: Pick<LocalWorkDeps, "executeTool" | "availableTools" | "env">,
): "subagent_interactive" | "tmux" | undefined {
  if (deps.executeTool && deps.availableTools?.includes("subagent_interactive")) return "subagent_interactive";
  if ((deps.env ?? process.env).TMUX) return "tmux";
  return undefined;
}

function subagentId(details: unknown): string | undefined {
  if (!details || typeof details !== "object") return undefined;
  const d = details as { id?: unknown; jobId?: unknown };
  if (typeof d.id === "string") return d.id;
  if (typeof d.jobId === "string") return d.jobId;
  return undefined;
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
  const backend: LocalTaskBackend | undefined = opts.mode === "pane" ? resolvePaneBackend(deps) : "session";
  if (!backend) {
    throw new Error("pane mode needs subagent_interactive or tmux (TMUX is not set); use session mode or start pi inside tmux");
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
    backend,
    openedAt: new Date().toISOString(),
  };
  const prompt = `${formatLocalTaskPrompt(task)}\n\nStart by reading the task and the code in the work directory.`;
  if (backend === "subagent_interactive") {
    let failure: string | undefined;
    try {
      const result = await deps.executeTool!("subagent_interactive", {
        task: prompt,
        cwd: task.workDir,
        name: `factory-${task.tracker}-${task.taskId}`,
        background: false,
      });
      if (result.isError) {
        failure = (result.content ?? []).map((c) => c.text ?? "").join("\n").trim() || "tool reported an error";
      } else {
        task.subagentId = subagentId(result.details);
      }
    } catch (err) {
      failure = err instanceof Error ? err.message : String(err);
    }
    if (failure !== undefined) {
      await client.handbackTask(task.taskId, { env: task.environment, tracker: task.tracker, note: "subagent failed to start" });
      throw new Error(`subagent_interactive failed: ${failure}`);
    }
  } else if (backend === "tmux") {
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

function taskRoots(task: ActiveLocalTask): string[] {
  return [...new Set([task.workDir, task.rootDir, ...task.repoDirs].filter(Boolean))];
}

export function isPathInsideTask(task: ActiveLocalTask, targetPath: string, cwd: string): boolean {
  const resolved = path.resolve(cwd, targetPath);
  return taskRoots(task).some((root) => {
    const rel = path.relative(path.resolve(root), resolved);
    return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
  });
}

/** Flags a `write`/`edit` call in a session-mode local task that targets a path outside the task checkout. */
export function checkLocalTaskToolCall(
  task: ActiveLocalTask | undefined,
  toolName: string,
  input: Record<string, unknown> | undefined,
  cwd: string,
): { outside: false } | { outside: true; targetPath: string; allowedRoots: string[] } {
  if (task?.mode !== "session" || (toolName !== "write" && toolName !== "edit")) return { outside: false };
  const targetPath = input?.path;
  if (typeof targetPath !== "string" || targetPath === "" || isPathInsideTask(task, targetPath, cwd)) return { outside: false };
  return { outside: true, targetPath: path.resolve(cwd, targetPath), allowedRoots: taskRoots(task) };
}
