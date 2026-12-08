import type { Overview, TaskCard } from "./types.ts";

export type OverviewDelta =
  | { kind: "factory_error"; factory: string; error: string }
  | { kind: "task_overdue"; factory: string; tracker: string; id: string; title: string; stage: string }
  | { kind: "task_stage_changed"; factory: string; tracker: string; id: string; title: string; from: string; to: string };

const MAX_NOTIFICATION_LINES = 5;

function tasksByKey(overview: Overview): Map<string, { factory: string; task: TaskCard }> {
  const out = new Map<string, { factory: string; task: TaskCard }>();
  for (const factory of overview.factories) {
    for (const group of factory.tasks.stages ?? []) {
      for (const task of group.tasks ?? []) {
        out.set(JSON.stringify([factory.name, task.tracker, task.id]), { factory: factory.name, task });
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
  for (const [key, { factory, task }] of tasksByKey(next)) {
    const before = prevTasks.get(key)?.task;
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
  return deltas;
}

function deltaLine(delta: OverviewDelta): string {
  switch (delta.kind) {
    case "factory_error":
      return `${delta.factory}: error: ${delta.error}`;
    case "task_overdue":
      return `${delta.factory}: ${delta.tracker}/${delta.id} overdue in ${delta.stage}: ${delta.title}`;
    case "task_stage_changed":
      return `${delta.factory}: ${delta.tracker}/${delta.id} ${delta.from} → ${delta.to}: ${delta.title}`;
  }
}

export function formatDeltaNotification(
  deltas: readonly OverviewDelta[],
): { message: string; level: "warning" | "info" } | undefined {
  if (deltas.length === 0) return undefined;
  const level = deltas.some((d) => d.kind === "factory_error" || d.kind === "task_overdue") ? "warning" : "info";
  const lines = deltas.slice(0, MAX_NOTIFICATION_LINES).map(deltaLine);
  if (deltas.length > MAX_NOTIFICATION_LINES) lines.push(`… +${deltas.length - MAX_NOTIFICATION_LINES} more`);
  return { message: lines.join("\n"), level };
}
