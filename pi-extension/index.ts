import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createTaskAutocompleteProvider } from "./autocomplete.ts";
import { resolveFactoryBinary } from "./binary.ts";
import { formatStatusBar, formatWidgetLines } from "./board.ts";
import { FactoryClient } from "./client.ts";
import { errorText, openBoard, registerFactoryCommand, SETTINGS_ENTRY, type FactoryRuntime, type FactorySettings } from "./commands.ts";
import { diffOverviews, formatDeltaNotification } from "./events.ts";
import {
  checkLocalTaskToolCall,
  formatLocalTaskPrompt,
  renderLocalTaskWidget,
  restoreActiveLocalTask,
  type LocalTaskStore,
} from "./local-work.ts";
import { registerFactoryTools } from "./tools.ts";
import type { Overview } from "./types.ts";

export const OVERVIEW_POLL_MS = 15_000;
const OVERVIEW_TIMEOUT_MS = 30_000;

const packageRoot = join(dirname(fileURLToPath(import.meta.url)), "..");

export interface FactoryExtensionOptions {
  /** Overrides binary discovery (tests, embedding). */
  resolveBinary?: () => Promise<string>;
  pollMs?: number;
}

function defaultBinaryResolver(): () => Promise<string> {
  let resolved: Promise<string> | undefined;
  // A failed resolution stays cached so the poll does not rebuild or redownload every 15s; /reload retries.
  return () =>
    (resolved ??= (async () => {
      const { version } = JSON.parse(readFileSync(join(packageRoot, "package.json"), "utf8")) as { version: string };
      return (await resolveFactoryBinary({ packageRoot, version })).path;
    })());
}

export function createFactoryExtension(options: FactoryExtensionOptions = {}): (pi: ExtensionAPI) => void {
  return (pi: ExtensionAPI) => {
    const bin = options.resolveBinary ?? defaultBinaryResolver();
    const store: LocalTaskStore = {};
    const settings: FactorySettings = {};
    let overview: Overview | undefined;
    let inFlight: Promise<Overview | undefined> | undefined;
    let timer: ReturnType<typeof setInterval> | undefined;
    let autocompleteRegistered = false;

    const renderProgress = (ctx: ExtensionContext) => {
      if (!ctx.hasUI) return;
      ctx.ui.setStatus("factory", formatStatusBar(overview, store.current));
      const lines = formatWidgetLines(overview);
      ctx.ui.setWidget("factory", lines.length ? lines : undefined);
    };

    const rt: FactoryRuntime = {
      pi,
      store,
      settings,
      client: (dir) => new FactoryClient({ bin, exec: (cmd, args, opts) => pi.exec(cmd, args, opts), dir, surface: settings.surface }),
      refresh: (ctx) =>
        (inFlight ??= rt
          .client(ctx.cwd)
          .overview({ timeoutMs: OVERVIEW_TIMEOUT_MS })
          .then(
            (next) => {
              const prev = overview;
              overview = next;
              renderProgress(ctx);
              const deltas = diffOverviews(prev, next);
              pi.events?.emit("factory:overview", { overview: next, deltas });
              if (ctx.hasUI) {
                const note = formatDeltaNotification(deltas);
                if (note) ctx.ui.notify(note.message, note.level);
              }
              return next;
            },
            (error: unknown) => {
              if (ctx.hasUI) ctx.ui.setStatus("factory", `factory: ${errorText(error).split("\n")[0]}`);
              return undefined;
            },
          )
          .finally(() => {
            inFlight = undefined;
          })),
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
      rt.renderLocal(ctx);
    };

    registerFactoryCommand(rt);
    registerFactoryTools(rt);
    pi.registerShortcut?.("ctrl+shift+f", { description: "Open go-slop-factory board", handler: async (ctx) => openBoard(rt, ctx) });

    pi.on("session_start", async (_event, ctx) => {
      restore(ctx);
      if (!ctx.hasUI) return;
      if (!autocompleteRegistered) {
        autocompleteRegistered = true;
        ctx.ui.addAutocompleteProvider?.(createTaskAutocompleteProvider(() => overview));
      }
      clearInterval(timer);
      void rt.refresh(ctx);
      timer = setInterval(() => void rt.refresh(ctx), options.pollMs ?? OVERVIEW_POLL_MS);
      timer.unref?.();
    });

    pi.on("session_tree", async (_event, ctx) => restore(ctx));

    pi.on("session_shutdown", async () => {
      clearInterval(timer);
      timer = undefined;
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

export default createFactoryExtension();
