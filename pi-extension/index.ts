import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createTaskAutocompleteProvider } from "./autocomplete.ts";
import { resolveFactoryBinary } from "./binary.ts";
import { formatAge, formatStatusBar, formatWidgetLines } from "./board.ts";
import { FactoryClient } from "./client.ts";
import { errorText, openBoard, registerFactoryCommand, SETTINGS_ENTRY, type FactoryRuntime, type FactorySettings } from "./commands.ts";
import { actionableDeltas, diffOverviews, formatAgentWakeMessage, formatDeltaNotification } from "./events.ts";
import {
  checkLocalTaskToolCall,
  formatLocalTaskPrompt,
  renderLocalTaskWidget,
  restoreActiveLocalTask,
  type LocalTaskStore,
} from "./local-work.ts";
import { registerFactoryTools } from "./tools.ts";
import type { Overview } from "./types.ts";

export const OVERVIEW_POLL_MS = 60_000;
const OVERVIEW_TIMEOUT_MS = 30_000;

const packageRoot = join(dirname(fileURLToPath(import.meta.url)), "..");

export interface FactoryExtensionOptions {
  /** Overrides binary discovery (tests, embedding). */
  resolveBinary?: () => Promise<string>;
  pollMs?: number;
  /** Poll budget for `factory --json overview`; defaults to `OVERVIEW_TIMEOUT_MS`, overridable with `FACTORY_OVERVIEW_TIMEOUT_MS`. */
  overviewTimeoutMs?: number;
}
/** Minimal exec surface so the seeding helper stays testable without a Pi runtime. */
export type SeedExec = (
  command: string,
  args: string[],
  options?: { timeout?: number },
) => Promise<{ code: number; stdout?: string }>;
/**
 * Copies the authenticated `gh` CLI token into `env.GH_TOKEN` once. The factory CLI reads that variable
 * from its own environment, and a host session launched without it polls GitHub anonymously until the
 * shared rate limit rejects it.
 */
export async function seedGithubToken(exec: SeedExec, env: NodeJS.ProcessEnv = process.env): Promise<void> {
  if (env.GH_TOKEN) return;
  try {
    const result = await exec("gh", ["auth", "token"], { timeout: 5_000 });
    const token = result.code === 0 ? (result.stdout ?? "").trim() : "";
    if (token) env.GH_TOKEN = token;
  } catch {
    // Leave it unset; the factory reports the missing token itself.
  }
}

function defaultBinaryResolver(): () => Promise<string> {
  let resolved: Promise<string> | undefined;
  // A failed resolution stays cached so the poll does not rebuild or redownload every 60s; /reload retries.
  return () =>
    (resolved ??= (async () => {
      const { version } = JSON.parse(readFileSync(join(packageRoot, "package.json"), "utf8")) as { version: string };
      return (await resolveFactoryBinary({ packageRoot, version })).path;
    })());
}

export function createFactoryExtension(options: FactoryExtensionOptions = {}): (pi: ExtensionAPI) => void {
  return (pi: ExtensionAPI) => {
    const bin = options.resolveBinary ?? defaultBinaryResolver();
    let ghToken: Promise<void> | undefined;
    const seedGhToken = () => (ghToken ??= seedGithubToken((cmd, args, opts) => pi.exec(cmd, args, opts)));
    const store: LocalTaskStore = {};
    const settings: FactorySettings = {};
    let overview: Overview | undefined;
    let overviewAt = 0;
    let pollFailures = 0;
    let pollError: string | undefined;
    let failedAt = 0;
    let lastUI: ExtensionContext | undefined;
    const lastCounts = new Map<string, { total: number; at: number }>();
    let inFlight: Promise<Overview | undefined> | undefined;
    let timer: ReturnType<typeof setInterval> | undefined;
    let autocompleteRegistered = false;

    const renderProgress = (ctx?: ExtensionContext) => {
      if (ctx?.hasUI) lastUI = ctx;
      const target = lastUI;
      if (!target) return;
      const visibleOverview = settings.watching ? overview : undefined;
      const stale =
        settings.watching && pollFailures > 0
          ? { ageText: formatAge(Date.now() - (overview ? overviewAt : failedAt)), error: pollError }
          : undefined;
      const lastKnown = new Map<string, { total: number; ageText: string }>();
      if (visibleOverview) {
        for (const [name, seen] of lastCounts) lastKnown.set(name, { total: seen.total, ageText: formatAge(Date.now() - seen.at) });
      }
      target.ui.setStatus("factory", formatStatusBar(visibleOverview, store.current, stale));
      const lines = formatWidgetLines(visibleOverview, 5, { stale, lastKnown });
      target.ui.setWidget("factory", lines.length ? lines : undefined);
    };

    const stopPolling = () => {
      clearInterval(timer);
      timer = undefined;
    };

    const dropSnapshot = () => {
      overview = undefined;
      overviewAt = 0;
      pollFailures = 0;
      pollError = undefined;
      failedAt = 0;
      lastCounts.clear();
    };

    const startPolling = (ctx: ExtensionContext) => {
      if (ctx.hasUI) lastUI = ctx;
      stopPolling();
      void rt.refresh(ctx);
      // Without any UI context there is nothing to paint, so the timer skips the expensive poll until one appears.
      timer = setInterval(() => {
        const target = lastUI;
        if (target) void rt.refresh(target);
      }, options.pollMs ?? OVERVIEW_POLL_MS);
      timer.unref?.();
    };

    const rt: FactoryRuntime = {
      pi,
      store,
      settings,
      client: (dir) =>
        new FactoryClient({
          bin,
          exec: async (cmd, args, opts) => {
            await seedGhToken();
            return pi.exec(cmd, args, opts);
          },
          dir,
          surface: settings.surface,
        }),
      refresh: (ctx) => {
        if (ctx.hasUI) lastUI = ctx;
        return (inFlight ??= rt
          .client(ctx.cwd)
          .overview({ only: settings.factories, timeoutMs: options.overviewTimeoutMs ?? OVERVIEW_TIMEOUT_MS })
          .then(
            (next) => {
              const prev = overview;
              overview = next;
              overviewAt = Date.now();
              pollFailures = 0;
              pollError = undefined;
              failedAt = 0;
              for (const f of next.factories) {
                // A stopped or errored poll reports no tasks; keep the last authoritative count to show instead of `0 tasks`.
                if (f.status.running && !f.error && !(f.tasks.errors?.length)) lastCounts.set(f.name, { total: f.tasks.total, at: overviewAt });
              }
              renderProgress();
              if (settings.watching) {
                const deltas = diffOverviews(prev, next);
                pi.events?.emit("factory:overview", { overview: next, deltas });
                if (ctx.hasUI) {
                  const note = formatDeltaNotification(deltas);
                  if (note) ctx.ui.notify(note.message, note.level);
                }
                const wake = formatAgentWakeMessage(deltas);
                if (wake && typeof pi.sendMessage === "function") {
                  pi.sendMessage(
                    { customType: "factory:event", content: wake, display: true, details: { deltas: actionableDeltas(deltas) } },
                    { triggerTurn: true, deliverAs: "followUp" },
                  );
                }
              }
              return next;
            },
            (error: unknown) => {
              // A failed poll is soft state: keep the last snapshot, mark it stale and let the next poll clear it.
              pollFailures += 1;
              pollError = errorText(error).split("\n")[0];
              if (!failedAt) failedAt = Date.now();
              renderProgress();
              return undefined;
            },
          )
          .finally(() => {
            inFlight = undefined;
          }));
      },
      setWatching: (ctx, enabled, factories) => {
        settings.watching = enabled;
        settings.factories = enabled ? (factories?.length ? factories : undefined) : undefined;
        pi.appendEntry<FactorySettings>(SETTINGS_ENTRY, { ...settings });
        if (enabled) {
          startPolling(ctx);
        } else {
          stopPolling();
          dropSnapshot();
          renderProgress(ctx);
        }
      },
      renderLocal: (ctx) => {
        renderLocalTaskWidget(ctx, store);
        renderProgress(ctx);
        if (ctx.hasUI) ctx.ui.setWorkingMessage?.(store.current ? `local ${store.current.tracker}/${store.current.taskId}` : undefined);
      },
    };

    const restore = (ctx: ExtensionContext) => {
      const branch = ctx.sessionManager.getBranch();
      store.current = restoreActiveLocalTask(branch);
      let saved: FactorySettings = {};
      for (const entry of branch) {
        if (entry.type === "custom" && entry.customType === SETTINGS_ENTRY) saved = (entry.data as FactorySettings | undefined) ?? {};
      }
      settings.surface = saved.surface;
      settings.watching = saved.watching === true;
      settings.factories = saved.factories;
      if (!settings.watching) {
        stopPolling();
        dropSnapshot();
      }
      rt.renderLocal(ctx);
    };

    registerFactoryCommand(rt);
    registerFactoryTools(rt);
    pi.registerShortcut?.("ctrl+alt+f", { description: "Open go-slop-factory board", handler: async (ctx) => openBoard(rt, ctx) });

    pi.on("session_start", async (_event, ctx) => {
      restore(ctx);
      if (ctx.hasUI && !autocompleteRegistered) {
        autocompleteRegistered = true;
        ctx.ui.addAutocompleteProvider?.(createTaskAutocompleteProvider(() => overview));
      }
      if (settings.watching) startPolling(ctx);
    });

    pi.on("session_tree", async (_event, ctx) => {
      restore(ctx);
      if (settings.watching) startPolling(ctx);
    });

    pi.on("session_shutdown", async () => {
      stopPolling();
    });

    pi.on("tool_call", async (event, ctx) => {
      const check = checkLocalTaskToolCall(store.current, event.toolName, event.input as Record<string, unknown> | undefined, ctx.cwd);
      if (!check.outside || !ctx.hasUI) return;
      const allowed = await ctx.ui.confirm(
        "Edit outside local factory task?",
        `${check.targetPath} is outside ${check.allowedRoots.join(", ")}. Allow this ${event.toolName}?`,
      );
      if (!allowed) return { block: true, reason: `Edit outside local factory task (${check.allowedRoots.join(", ")}) was declined` };
    });

    pi.on("before_agent_start", async (event) => {
      const task = store.current;
      if (!task || task.mode !== "session") return;
      return { systemPrompt: `${event.systemPrompt}\n\n${formatLocalTaskPrompt(task)}` };
    });
  };
}

export default createFactoryExtension({
  // A slow `task list` in a working factory can near the 30s default; the operator can widen it without a rebuild.
  overviewTimeoutMs: Number(process.env.FACTORY_OVERVIEW_TIMEOUT_MS) || undefined,
});
