// Shapes of the `factory --json` CLI output and the exec seam shared by the extension modules.

export interface ExecOptions {
  cwd?: string;
  timeout?: number;
  signal?: AbortSignal;
}

export interface ExecResult {
  stdout: string;
  stderr: string;
  code: number;
  killed?: boolean;
}

/** Same call shape as `pi.exec`. */
export type ExecFn = (command: string, args: string[], options?: ExecOptions) => Promise<ExecResult>;

export type FactorySurface = "local" | "air";

export interface DoctorFinding {
  level: string;
  check: string;
  message: string;
  fix?: string;
}

export interface DoctorReport {
  factory: string;
  surface: string;
  ok: boolean;
  findings: DoctorFinding[] | null;
}

export interface DeployItem {
  action: string;
  kind: string;
  name: string;
  detail?: string;
}

export interface DeployPlan {
  surface: string;
  items: DeployItem[];
}

export interface FactoryStatus {
  surface: string;
  deployed: boolean;
  running: boolean;
  pid?: number;
  active_runs: number;
  detail?: string;
}

export interface PRSummary {
  number: number;
  ci: string;
  head: string;
  url: string;
}

export interface TaskCard {
  tracker: string;
  id: string;
  environment: string;
  title: string;
  stage: string;
  labels: string[] | null;
  assignee?: string;
  url?: string;
  stage_since?: string;
  stage_age_minutes: number;
  timeout_minutes?: number;
  overdue: boolean;
  needs_reply?: boolean;
  pr?: PRSummary;
  cost_usd?: number;
}

export interface StageGroup {
  stage: string;
  kind: string;
  tasks: TaskCard[] | null;
}

export interface TasksInfo {
  stages: StageGroup[] | null;
  total: number;
  overdue: number;
  errors: string[] | null;
  cost_usd?: number;
}

export interface OverviewFactory {
  name: string;
  dir: string;
  surface: string;
  status: FactoryStatus;
  tasks: TasksInfo;
  error?: string;
  cost_usd?: number;
}

export interface Overview {
  generated_at: string;
  factories: OverviewFactory[];
}

export interface TaskFacts {
  id: string;
  tracker: string;
  title: string;
  body?: string;
  stage: string;
  state?: string;
  labels?: string[] | null;
  url?: string;
  closed?: boolean;
}

/** Token and cost counters the factory reports for a run; either naming of the token counts may appear. */
export interface RunUsage {
  input_tokens?: number;
  output_tokens?: number;
  cache_tokens?: number;
  tokens_in?: number;
  tokens_out?: number;
  cost_usd?: number;
}

export interface RunFacts {
  active_run_id?: string;
  node?: string;
  outcome?: string;
  note?: string;
  fix_rounds?: number;
  agent_runs?: number;
  tokens_in?: number;
  tokens_out?: number;
  cost_usd?: number;
  usage?: RunUsage;
}

export interface RunView {
  run_id?: string;
  id?: string;
  node?: string;
  agent?: string;
  model?: string;
  state?: string;
  status?: string;
  outcome?: string;
  note?: string;
  started_at?: string;
  finished_at?: string;
  cost_usd?: number;
  usage?: RunUsage;
}

export interface TaskComment {
  id?: string;
  author?: string;
  is_bot?: boolean;
  body?: string;
  created_at?: string;
}

/** Same shape as Pi's `Usage`. */
export interface PiUsage {
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  totalTokens: number;
  cost: { input: number; output: number; cacheRead: number; cacheWrite: number; total: number };
}

export interface TaskDetail {
  task: TaskFacts;
  labels?: string[] | null;
  body?: string;
  pr?: (Partial<PRSummary> & { branch?: string }) | null;
  history: unknown[] | null;
  comments: TaskComment[] | null;
  runs: RunView[] | null;
  branch?: string;
  work_dir?: string;
}

export interface ReplyResult {
  tracker: string;
  id: string;
  comment: TaskComment;
  tick?: TickResult | null;
  queued?: boolean;
  limits_reset?: boolean;
  reset_at?: string;
}

export interface CreatedTask {
  tracker: string;
  id: string;
  title: string;
  stage: string;
  url?: string;
}

export interface SubmitResult {
  created: CreatedTask[];
}

/** One task for `task submit`; several go through `--batch file.json` as a JSON array of these. */
export interface TaskSubmission {
  title: string;
  body?: string;
  stage?: string;
  labels?: string[];
}

export interface TaskTarget {
  env?: string;
  tracker?: string;
}

/** `task open` result: a leased checkout the user works in by hand. */
export interface OpenedTask {
  factory: string;
  environment: string;
  task: TaskFacts;
  pr?: unknown;
  root_dir: string;
  work_dir: string;
  repo_dirs: Record<string, string> | null;
  branch: string;
  eligible_node?: string;
  outcomes?: string[] | null;
  lease_id: string;
}

export interface HandbackResult {
  released: boolean;
  pushed?: boolean;
  head_sha?: string;
  tick?: unknown;
  /** Another driver holds the task: the daemon applies the outcome on its next pass. */
  queued?: boolean;
}

export interface PluginsInfo {
  plugins?: string[];
  trackers?: string[];
  vcs?: string[];
  surfaces?: string[];
  event_sources?: string[];
  notification_channels?: string[];
  [key: string]: unknown;
}

export interface TickEffect {
  key: string;
  kind: string;
  target: { kind: string; id: string };
  args?: Record<string, unknown>;
}

/** `factory run --json` (null when nothing ran) and local `factory trigger --json`. */
export interface TickResult {
  event: { key: string; kind: string; environment?: string; task?: { tracker: string; id: string }; data?: Record<string, unknown> };
  facts: { task: TaskFacts; run?: RunFacts; [key: string]: unknown };
  usage?: RunUsage;
  traces: { rule_id: string; matched: boolean; reason?: string }[] | null;
  effects: TickEffect[] | null;
  applied: number;
  dry_run: boolean;
}

/** `factory trigger --json`: the local engine's tick, or the receiver's reply with `--url`. */
export type TriggerResult =
  | { mode: "local"; webhook: string; tick: TickResult | null; queued?: boolean }
  | { mode: "remote"; webhook: string; status: number; response: unknown };

/** `factory task followup --json` result. */
export interface FollowupResult {
  run_id: string;
  tracker: string;
  task_id: string;
  environment: string;
  node?: string;
  agent: string;
  model?: string;
  harness: string;
  executor: string;
  branch?: string;
  container?: string;
  session_id?: string;
  resumed?: boolean;
  state: string;
  exit_code: number;
  stdout?: string;
  stderr?: string;
  log_path?: string;
  usage?: RunUsage;
  pushed?: boolean;
  head_sha?: string;
  tick?: TickResult | null;
  queued?: boolean;
}

/** `factory task exec --json` result. */
export interface ExecTaskResult {
  run_id: string;
  tracker: string;
  task_id: string;
  environment: string;
  executor: string;
  branch?: string;
  work_dir?: string;
  container?: string;
  exit_code: number;
  stdout?: string;
  stderr?: string;
  log_path?: string;
  pushed?: boolean;
  head_sha?: string;
}
