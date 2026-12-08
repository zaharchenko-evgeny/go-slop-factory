import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { resolveFactoryBinary } from "./binary.ts";
import { formatStatusBar, formatWidgetLines } from "./board.ts";
import { FactoryClient } from "./client.ts";
import { errorText, registerFactoryCommand, SETTINGS_ENTRY, type FactoryRuntime, type FactorySettings } from "./commands.ts";
import { formatLocalTaskPrompt, renderLocalTaskWidget, restoreActiveLocalTask, type LocalTaskStore } from "./local-work.ts";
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
              overview = next;
              renderProgress(ctx);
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
    };

    const restore = (ctx: ExtensionContext) => {
      const branch = ctx.sessionManager.getBranch();
      store.current = restoreActiveLocalTask(branch);
      let saved: FactorySettings = {};
      for (const entry of branch) {
        if (entry.type === "custom" && entry.customType === SETTINGS_ENTRY) saved = (entry.data as FactorySettings | undefined) ?? {};
      }
      settings.surface = saved.surface;
      renderLocalTaskWidget(ctx, store);
      renderProgress(ctx);
    };

    registerFactoryCommand(rt);
    registerFactoryTools(rt);

    pi.on("session_start", async (_event, ctx) => {
      restore(ctx);
      if (!ctx.hasUI) return;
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

    pi.on("before_agent_start", async (event) => {
      const task = store.current;
      if (!task || task.mode !== "session") return;
      return { systemPrompt: `${event.systemPrompt}\n\n${formatLocalTaskPrompt(task)}` };
    });
  };
}

export default createFactoryExtension();
