import type { Overview, TaskCard } from "./types.ts";

export type OverviewDelta =
  | { kind: "factory_error"; factory: string; error: string }
  | { kind: "task_needs_reply"; factory: string; dir: string; tracker: string; id: string; title: string; stage: string; environment: string }
  | { kind: "task_overdue"; factory: string; tracker: string; id: string; title: string; stage: string }
  | { kind: "task_stage_changed"; factory: string; tracker: string; id: string; title: string; from: string; to: string }
  | { kind: "task_finished"; factory: string; dir: string; tracker: string; id: string; title: string; from: string; environment: string };

const MAX_NOTIFICATION_LINES = 5;

function tasksByKey(overview: Overview): Map<string, { factory: string; dir: string; task: TaskCard }> {
  const out = new Map<string, { factory: string; dir: string; task: TaskCard }>();
  for (const factory of overview.factories) {
    for (const group of factory.tasks.stages ?? []) {
      for (const task of group.tasks ?? []) {
        out.set(JSON.stringify([factory.name, task.tracker, task.id]), { factory: factory.name, dir: factory.dir, task });
      }
    }
  }
  return out;
}

/** Changes between two overview polls worth telling the user about; the first poll yields none. */
export function diffOverviews(prev: Overview | undefined, next: Overview): OverviewDelta[] {
  if (!prev) return [];
  const deltas: OverviewDelta[] = [];
  const prevFactories = new Map(prev.factories.map((f) => [f.name, f]));
  const nextFactories = new Map(next.factories.map((f) => [f.name, f]));
  for (const factory of next.factories) {
    const before = prevFactories.get(factory.name);
    if (factory.error && factory.error !== before?.error) {
      deltas.push({ kind: "factory_error", factory: factory.name, error: factory.error });
    }
    const seen = new Set(before?.tasks.errors ?? []);
    for (const error of factory.tasks.errors ?? []) {
      if (!seen.has(error)) deltas.push({ kind: "factory_error", factory: factory.name, error });
    }
  }
  const prevTasks = tasksByKey(prev);
  const nextTasks = tasksByKey(next);
  for (const [key, { factory, dir, task }] of nextTasks) {
    const before = prevTasks.get(key)?.task;
    if (task.needs_reply && !before?.needs_reply) {
      deltas.push({
        kind: "task_needs_reply",
        factory,
        dir,
        tracker: task.tracker,
        id: task.id,
        title: task.title,
        stage: task.stage,
        environment: task.environment,
      });
    }
    if (task.overdue && !before?.overdue) {
      deltas.push({ kind: "task_overdue", factory, tracker: task.tracker, id: task.id, title: task.title, stage: task.stage });
    }
    if (before && before.stage !== task.stage) {
      deltas.push({
        kind: "task_stage_changed",
        factory,
        tracker: task.tracker,
        id: task.id,
        title: task.title,
        from: before.stage,
        to: task.stage,
      });
    }
  }
  for (const [key, { factory, dir, task }] of prevTasks) {
    if (nextTasks.has(key)) continue;
    const nf = nextFactories.get(factory);
    // Only treat disappearance as finished when that factory polled cleanly without errors.
    if (!nf || nf.error || (nf.tasks.errors?.length ?? 0) > 0) continue;
    deltas.push({
      kind: "task_finished",
      factory,
      dir,
      tracker: task.tracker,
      id: task.id,
      title: task.title,
      from: task.stage,
      environment: task.environment,
    });
  }
  return deltas;
}

function deltaLine(delta: OverviewDelta): string {
  switch (delta.kind) {
    case "factory_error":
      return `${delta.factory}: error: ${delta.error}`;
    case "task_needs_reply":
      return `${delta.factory}: ${delta.tracker}/${delta.id} needs reply in ${delta.stage}: ${delta.title}`;
    case "task_overdue":
      return `${delta.factory}: ${delta.tracker}/${delta.id} overdue in ${delta.stage}: ${delta.title}`;
    case "task_stage_changed":
      return `${delta.factory}: ${delta.tracker}/${delta.id} ${delta.from} → ${delta.to}: ${delta.title}`;
    case "task_finished":
      return `${delta.factory}: ${delta.tracker}/${delta.id} finished (was ${delta.from}): ${delta.title}`;
  }
}

export function formatDeltaNotification(
  deltas: readonly OverviewDelta[],
): { message: string; level: "warning" | "info" } | undefined {
  if (deltas.length === 0) return undefined;
  const level = deltas.some((d) => d.kind === "factory_error" || d.kind === "task_overdue" || d.kind === "task_needs_reply")
    ? "warning"
    : "info";
  const lines = deltas.slice(0, MAX_NOTIFICATION_LINES).map(deltaLine);
  if (deltas.length > MAX_NOTIFICATION_LINES) lines.push(`… +${deltas.length - MAX_NOTIFICATION_LINES} more`);
  return { message: lines.join("\n"), level };
}

/** Actionable deltas that should wake the agent with a follow-up turn (skips routine working stage moves). */
export function actionableDeltas(deltas: readonly OverviewDelta[]): OverviewDelta[] {
  return deltas.filter((d) => d.kind !== "task_stage_changed");
}

/** Concise wake prompt for Pi's agent when background polling sees a reply request, finish, overdue task, or error. */
export function formatAgentWakeMessage(deltas: readonly OverviewDelta[]): string | undefined {
  const actionable = actionableDeltas(deltas);
  if (actionable.length === 0) return undefined;
  const lines = ["Factory background update:"];
  for (const d of actionable) {
    switch (d.kind) {
      case "task_needs_reply":
        lines.push(
          `- NEEDS REPLY: ${d.factory} (dir=${d.dir}) ${d.tracker}:${d.id} [${d.stage}] ${d.title} — call factory_task_show, summarize the task context in 2-3 lines with the exact question for the user, and send their reply with factory_task_reply (or tracker URL for external trackers).`,
        );
        break;
      case "task_finished":
        lines.push(
          `- FINISHED: ${d.factory} (dir=${d.dir}) ${d.tracker}:${d.id} (left ${d.from}) ${d.title} — call factory_task_show to confirm its final stage and PR URL, then report the outcome concisely.`,
        );
        break;
      case "task_overdue":
        lines.push(`- OVERDUE: ${d.factory} ${d.tracker}:${d.id} [${d.stage}] ${d.title} — inspect with factory_task_show and report why it stalled.`);
        break;
      case "factory_error":
        lines.push(`- ERROR: ${d.factory}: ${d.error}`);
        break;
    }
  }
  return lines.join("\n");
}
