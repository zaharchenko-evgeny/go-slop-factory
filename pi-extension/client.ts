import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type {
  DeployPlan,
  DoctorReport,
  ExecFn,
  ExecResult,
  ExecTaskResult,
  FactoryStatus,
  FollowupResult,
  HandbackResult,
  OpenedTask,
  Overview,
  PluginsInfo,
  ReplyResult,
  SubmitResult,
  TaskDetail,
  TaskFacts,
  TasksInfo,
  TaskSubmission,
  TaskTarget,
  TickResult,
  TriggerResult,
} from "./types.ts";

const DEFAULT_TIMEOUT_MS = 5 * 60_000;

export interface FactoryClientOptions {
  /** Resolves the factory binary path; called on every command so resolution can stay lazy and cached by the caller. */
  bin: () => Promise<string>;
  exec: ExecFn;
  /** Factory definition directory passed as `-C`. */
  dir: string;
  /** `--surface` override; omitted when undefined. */
  surface?: string;
  timeoutMs?: number;
}

export interface RunOptions {
  signal?: AbortSignal;
  timeoutMs?: number;
}

export class FactoryCommandError extends Error {
  readonly args: string[];
  readonly code: number;
  readonly stderr: string;

  constructor(args: string[], result: ExecResult) {
    super(formatFactoryError(args, result));
    this.name = "FactoryCommandError";
    this.args = args;
    this.code = result.code;
    this.stderr = result.stderr;
  }
}

/** One readable line for a failed CLI call, without the binary's own `factory:` prefix. */
export function formatFactoryError(args: string[], result: ExecResult): string {
  const command = args.filter((a) => !a.startsWith("-")).slice(0, 2).join(" ") || "factory";
  const output = (result.stderr.trim() || result.stdout.trim()).replace(/^factory:\s*/gm, "");
  const reason = result.killed ? "killed (timeout or abort)" : `exit ${result.code}`;
  return `factory ${command} failed (${reason})${output ? `: ${output}` : ""}`;
}

function flag(name: string, value: string | undefined): string[] {
  return value === undefined || value === "" ? [] : [name, value];
}

function targetFlags(target: TaskTarget | undefined): string[] {
  return [...flag("--env", target?.env), ...flag("--tracker", target?.tracker)];
}

export class FactoryClient {
  readonly dir: string;
  readonly surface: string | undefined;
  private readonly options: FactoryClientOptions;

  constructor(options: FactoryClientOptions) {
    this.options = options;
    this.dir = options.dir;
    this.surface = options.surface;
  }

  /** Same binary and exec, another factory directory or surface. */
  with(overrides: { dir?: string; surface?: string }): FactoryClient {
    return new FactoryClient({ ...this.options, ...overrides });
  }

  /** Full argv after the binary: global flags first, as Go's flag package requires. */
  argv(args: string[]): string[] {
    return ["-C", this.dir, ...flag("--surface", this.surface), "--json", ...args];
  }

  async runText(args: string[], run: RunOptions = {}): Promise<string> {
    const argv = this.argv(args);
    const result = await this.options.exec(await this.options.bin(), argv, {
      signal: run.signal,
      timeout: run.timeoutMs ?? this.options.timeoutMs ?? DEFAULT_TIMEOUT_MS,
    });
    if (result.code !== 0 || result.killed) throw new FactoryCommandError(args, result);
    return result.stdout.trim();
  }

  async runJson<T>(args: string[], run: RunOptions = {}): Promise<T> {
    const stdout = await this.runText(args, run);
    try {
      return JSON.parse(stdout) as T;
    } catch {
      throw new Error(`factory ${args.slice(0, 2).join(" ")} returned invalid JSON: ${stdout.slice(0, 200)}`);
    }
  }

  plugins(): Promise<PluginsInfo> {
    return this.runJson(["plugins"]);
  }

  init(name: string, opts: { tracker?: string; surface?: string; template?: "minimal" | "multi-repo" } = {}): Promise<string> {
    return this.runText([
      "init",
      name,
      ...flag("--tracker", opts.tracker),
      ...flag("--surface", opts.surface),
      ...flag("--template", opts.template),
    ]);
  }

  doctor(): Promise<DoctorReport> {
    return this.runJson(["doctor"]);
  }

  deploy(opts: { plan: boolean }, run?: RunOptions): Promise<DeployPlan> {
    return this.runJson(opts.plan ? ["deploy", "--plan"] : ["deploy"], run);
  }

  undeploy(opts: { purge?: boolean } = {}): Promise<string> {
    return this.runText(opts.purge ? ["undeploy", "--purge"] : ["undeploy"]);
  }

  start(): Promise<string> {
    return this.runText(["start", "--background"]);
  }

  stop(opts: { now?: boolean } = {}): Promise<string> {
    return this.runText(opts.now ? ["stop", "--now"] : ["stop"]);
  }

  /** Stops the local daemon, waits until it exits, then starts it again in the background. */
  async restart(opts: { now?: boolean; timeoutMs?: number } = {}, run?: RunOptions): Promise<string> {
    await this.stop({ now: opts.now });
    const deadline = Date.now() + (opts.timeoutMs ?? 15_000);
    while (Date.now() < deadline) {
      const st = await this.status(run);
      if (!st.running) break;
      await new Promise((r) => setTimeout(r, 100));
    }
    const st = await this.status(run);
    if (st.running) throw new Error("factory stop timed out before restart; daemon is still running");
    return this.start();
  }

  status(run?: RunOptions): Promise<FactoryStatus> {
    return this.runJson(["status"], run);
  }

  overview(run: RunOptions & { only?: string[] } = {}): Promise<Overview> {
    const only = (run.only ?? []).flatMap((name) => ["--only", name]);
    return this.runJson(["overview", ...only], run);
  }

  registryList(): Promise<unknown> {
    return this.runJson(["registry", "list"]);
  }

  registryAdd(dir: string): Promise<string> {
    return this.runText(["registry", "add", dir]);
  }

  registryRemove(name: string): Promise<string> {
    return this.runText(["registry", "remove", name]);
  }

  /** One task goes as flags; several go as a temporary `--batch` JSON file. */
  async submitTasks(tasks: TaskSubmission[], target: TaskTarget & { stage?: string } = {}): Promise<SubmitResult> {
    if (tasks.length === 0) throw new Error("no tasks to submit");
    const common = [...flag("--stage", target.stage), ...targetFlags(target)];
    if (tasks.length === 1) {
      const [task] = tasks;
      return this.runJson([
        "task",
        "submit",
        "--title",
        task.title,
        ...flag("--body", task.body),
        ...flag("--stage", task.stage ?? target.stage),
        ...targetFlags(target),
        ...flag("--labels", task.labels?.join(",")),
      ]);
    }
    const tmp = await mkdtemp(join(tmpdir(), "factory-batch-"));
    try {
      const file = join(tmp, "tasks.json");
      await writeFile(file, JSON.stringify(tasks));
      return await this.runJson(["task", "submit", "--batch", file, ...common]);
    } finally {
      await rm(tmp, { recursive: true, force: true });
    }
  }

  attachTask(ref: string, target: TaskTarget & { stage?: string } = {}): Promise<TaskFacts> {
    return this.runJson(["task", "attach", ref, ...flag("--stage", target.stage), ...targetFlags(target)]);
  }

  listTasks(filter: { env?: string; stage?: string } = {}): Promise<TasksInfo> {
    return this.runJson(["task", "list", ...flag("--env", filter.env), ...flag("--stage", filter.stage)]);
  }

  showTask(ref: string, target?: TaskTarget): Promise<TaskDetail> {
    return this.runJson(["task", "show", ref, ...targetFlags(target)]);
  }

  replyTask(ref: string, message: string, target?: TaskTarget & { author?: string; resetLimits?: boolean }): Promise<ReplyResult> {
    return this.runJson([
      "task",
      "reply",
      ref,
      message,
      ...(target?.resetLimits ? ["--reset-limits"] : []),
      ...flag("--author", target?.author),
      ...targetFlags(target),
    ]);
  }

  openTask(ref: string, target?: TaskTarget): Promise<OpenedTask> {
    return this.runJson(["task", "open", ref, ...targetFlags(target)]);
  }

  /** Drives one task to a waiting or final stage (`--step`: at most one node); null when nothing ran. */
  runTask(ref: string, opts: TaskTarget & { step?: boolean; dryRun?: boolean } = {}, run?: RunOptions): Promise<TickResult | null> {
    return this.runJson(
      ["run", ref, ...(opts.step ? ["--step"] : []), ...(opts.dryRun ? ["--dry-run"] : []), ...targetFlags(opts)],
      run,
    );
  }

  /** Fires a configured webhook: POSTed to `url` when given, otherwise processed by the local engine (even with $FACTORY_WEBHOOK_URL set). */
  triggerWebhook(
    name: string,
    opts: { payload?: unknown; url?: string; env?: string; dryRun?: boolean } = {},
    run?: RunOptions,
  ): Promise<TriggerResult> {
    return this.runJson(
      [
        "trigger",
        name,
        ...flag("--payload", opts.payload === undefined ? undefined : JSON.stringify(opts.payload)),
        ...(opts.url ? ["--url", opts.url] : ["--local"]),
        ...flag("--env", opts.env),
        ...(opts.dryRun ? ["--dry-run"] : []),
      ],
      run,
    );
  }

  handbackTask(ref: string, opts: TaskTarget & { outcome?: string; note?: string; push?: boolean } = {}): Promise<HandbackResult> {
    return this.runJson([
      "task",
      "handback",
      ref,
      ...flag("--outcome", opts.outcome),
      ...flag("--note", opts.note),
      ...(opts.push ? ["--push"] : []),
      ...targetFlags(opts),
    ]);
  }

  followupTask(
    ref: string,
    prompt: string,
    opts: TaskTarget & {
      node?: string;
      agent?: string;
      branch?: string;
      resume?: boolean;
      session?: string;
      push?: boolean;
      outcome?: string;
      note?: string;
    } = {},
    run?: RunOptions,
  ): Promise<FollowupResult> {
    return this.runJson(
      [
        "task",
        "followup",
        ref,
        "--prompt",
        prompt,
        ...flag("--node", opts.node),
        ...flag("--agent", opts.agent),
        ...flag("--branch", opts.branch),
        ...(opts.resume === false ? ["--no-resume"] : []),
        ...flag("--session", opts.session),
        ...(opts.push ? ["--push"] : []),
        ...flag("--outcome", opts.outcome),
        ...flag("--note", opts.note),
        ...targetFlags(opts),
      ],
      run,
    );
  }

  execTask(
    ref: string,
    command: string[],
    opts: TaskTarget & { branch?: string; push?: boolean } = {},
    run?: RunOptions,
  ): Promise<ExecTaskResult> {
    return this.runJson(
      [
        "task",
        "exec",
        ref,
        ...flag("--branch", opts.branch),
        ...(opts.push ? ["--push"] : []),
        ...targetFlags(opts),
        "--",
        ...command,
      ],
      run,
    );
  }
}
