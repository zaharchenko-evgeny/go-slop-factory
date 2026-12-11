import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";
import {
  formatCreated,
  formatDeployPlan,
  formatDoctor,
  formatStatus,
  formatTick,
  formatTrigger,
  localWorkDeps,
  SETTINGS_ENTRY,
  type FactoryRuntime,
} from "./commands.ts";
import { handbackTask, openTaskLocally } from "./local-work.ts";
import {
  renderFactoryCall,
  renderFactoryResult,
  type ToolRenderContext,
  type ToolRenderOptions,
  type ToolResultLike,
  type ToolTheme,
} from "./render.ts";
import { extractTickUsage } from "./usage.ts";

const FACTORY_NAMESPACE = { name: "factory", description: "go-slop-factory control, overview, and local task tools" };

const dirParam = Type.Optional(Type.String({ description: "Factory definition directory (default: the current directory)" }));
const envParam = Type.Optional(Type.String({ description: "Factory environment name" }));
const trackerParam = Type.Optional(Type.String({ description: "Tracker name when the environment has several" }));
const labelsParam = Type.Optional(Type.Array(Type.String()));

function result(text: string, details: unknown) {
  return { content: [{ type: "text" as const, text }], details };
}

function progress(text: string) {
  return { content: [{ type: "text" as const, text }], details: undefined };
}

/** The name, namespace and renderers every factory tool shares. */
function factoryTool(name: string) {
  return {
    name,
    namespace: FACTORY_NAMESPACE,
    renderCall: (args: unknown, theme: ToolTheme) => renderFactoryCall(name, args as Record<string, unknown>, theme),
    renderResult: (res: ToolResultLike, opts: ToolRenderOptions, theme: ToolTheme, ctx?: ToolRenderContext) =>
      renderFactoryResult(name, res, opts, theme, ctx),
  };
}

export function registerFactoryTools(rt: FactoryRuntime): void {
  const clientFor = (ctx: ExtensionContext, dir?: string) => rt.client(dir ?? ctx.cwd);

  rt.pi.registerTool({
    ...factoryTool("factory_configure"),
    label: "Factory configure",
    description:
      "Inspect or set up a go-slop-factory definition: run doctor, list plugins, create a factory (init), switch the session surface (local/air), or manage the multi-factory overview registry.",
    promptSnippet: "Check, create or configure a go-slop-factory definition",
    parameters: Type.Object({
      action: Type.Union(
        [
          Type.Literal("doctor"),
          Type.Literal("plugins"),
          Type.Literal("init"),
          Type.Literal("set_surface"),
          Type.Literal("registry_list"),
          Type.Literal("registry_add"),
          Type.Literal("registry_remove"),
        ],
        { description: "What to do" },
      ),
      name: Type.Optional(Type.String({ description: "init: factory name; registry_remove: factory name" })),
      tracker: Type.Optional(Type.String({ description: "init: tracker plugin, e.g. sqlite or github-issues" })),
      surface: Type.Optional(Type.String({ description: "init or set_surface: local or air; set_surface with empty string resets" })),
      template: Type.Optional(Type.Union([Type.Literal("minimal"), Type.Literal("multi-repo")], { description: "init template" })),
      dir: dirParam,
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const client = clientFor(ctx, params.dir);
      switch (params.action) {
        case "doctor": {
          const report = await client.doctor();
          return result(formatDoctor(report), report);
        }
        case "plugins": {
          const plugins = await client.plugins();
          return result(JSON.stringify(plugins, null, 2), plugins);
        }
        case "init": {
          if (!params.name) throw new Error("init needs name");
          const output = await client.init(params.name, { tracker: params.tracker, surface: params.surface, template: params.template });
          return result(output || `created factory ${params.name}`, { output });
        }
        case "set_surface": {
          rt.settings.surface = params.surface || undefined;
          rt.pi.appendEntry(SETTINGS_ENTRY, { ...rt.settings });
          return result(`surface for this session: ${rt.settings.surface ?? "factory default"}`, { ...rt.settings });
        }
        case "registry_list": {
          const list = await client.registryList();
          return result(JSON.stringify(list, null, 2), list);
        }
        case "registry_add": {
          const output = await client.registryAdd(params.dir ?? ctx.cwd);
          return result(output || "registered", { output });
        }
        case "registry_remove": {
          if (!params.name) throw new Error("registry_remove needs name");
          const output = await client.registryRemove(params.name);
          return result(output || `removed ${params.name}`, { output });
        }
      }
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_deploy"),
    label: "Factory deploy",
    description:
      "Show (planOnly, the default) or apply the deploy plan of a go-slop-factory: surface setup and tracker stages. Applying asks the user to confirm when a UI is available.",
    promptSnippet: "Preview or apply a go-slop-factory deploy",
    promptGuidelines: ["Call factory_deploy with planOnly true first and show the plan before applying it."],
    parameters: Type.Object({
      planOnly: Type.Optional(Type.Boolean({ description: "Only show the plan (default true)", default: true })),
      dir: dirParam,
    }),
    async execute(_id, params, signal, onUpdate, ctx) {
      const client = clientFor(ctx, params.dir);
      onUpdate?.(progress("planning deploy…"));
      const plan = await client.deploy({ plan: true }, { signal });
      if (params.planOnly !== false || plan.items.length === 0) return result(formatDeployPlan(plan), { applied: false, plan });
      if (ctx.hasUI && !(await ctx.ui.confirm("Apply deploy plan?", formatDeployPlan(plan)))) {
        return result("user declined the deploy", { applied: false, plan });
      }
      onUpdate?.(progress("applying deploy…"));
      const applied = await client.deploy({ plan: false }, { signal });
      return result(`deployed\n${formatDeployPlan(applied)}`, { applied: true, plan: applied });
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_submit_task"),
    label: "Factory submit task",
    description:
      "Put work into a go-slop-factory: attach an existing tracker ticket (ref), create one task (title/body), or create several (tasks[]). Local trackers (sqlite, markdown) store tasks in the factory's local database.",
    promptSnippet: "Submit or attach tasks to a go-slop-factory",
    parameters: Type.Object({
      ref: Type.Optional(Type.String({ description: "Existing tracker ticket to attach, e.g. 123 or PROJ-45" })),
      title: Type.Optional(Type.String()),
      body: Type.Optional(Type.String()),
      labels: labelsParam,
      tasks: Type.Optional(
        Type.Array(
          Type.Object({ title: Type.String(), body: Type.Optional(Type.String()), stage: Type.Optional(Type.String()), labels: labelsParam }),
          { description: "Several tasks submitted as one batch" },
        ),
      ),
      stage: Type.Optional(Type.String({ description: "Starting stage" })),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const client = clientFor(ctx, params.dir);
      const target = { env: params.env, tracker: params.tracker, stage: params.stage };
      if (params.ref) {
        const task = await client.attachTask(params.ref, target);
        return result(`attached ${task.tracker}/${task.id} [${task.stage}] ${task.title}`, task);
      }
      const tasks = params.tasks?.length ? params.tasks : params.title ? [{ title: params.title, body: params.body, labels: params.labels }] : [];
      if (tasks.length === 0) throw new Error("give ref, title, or tasks");
      const submitted = await client.submitTasks(tasks, target);
      if (rt.settings.watching) void rt.refresh(ctx);
      return result(`submitted ${submitted.created.length} task(s):\n${formatCreated(submitted.created)}`, submitted);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_overview"),
    label: "Factory overview",
    description:
      "Progress of go-slop-factory factories: with no dir, every registered factory with its stage counts; with dir, that factory's task list (optionally filtered by env/stage).",
    promptSnippet: "Show progress of registered go-slop-factory factories and their tasks",
    parameters: Type.Object({ dir: dirParam, env: envParam, stage: Type.Optional(Type.String()) }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      if (!params.dir) {
        const overview = rt.settings.watching ? ((await rt.refresh(ctx)) ?? (await clientFor(ctx).overview())) : await clientFor(ctx).overview();
        return result(JSON.stringify(overview, null, 2), overview);
      }
      const tasks = await clientFor(ctx, params.dir).listTasks({ env: params.env, stage: params.stage });
      return result(JSON.stringify(tasks, null, 2), tasks);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_lifecycle"),
    label: "Factory lifecycle",
    description:
      "Start, stop, restart, undeploy or check the status of a go-slop-factory on its surface (local loop or Air automations); watch/unwatch toggles background monitoring in this Pi session; run drives one task (ref) to a waiting or final stage; trigger fires a configured webhook (POST to url, otherwise processed locally).",
    promptSnippet: "Start, stop, restart, watch, unwatch, undeploy or check a go-slop-factory; run one task or fire a webhook",
    promptGuidelines: ["Use factory_lifecycle run or trigger with dryRun true first to preview the effects."],
    parameters: Type.Object({
      action: Type.Union(
        [
          Type.Literal("status"),
          Type.Literal("start"),
          Type.Literal("stop"),
          Type.Literal("restart"),
          Type.Literal("watch"),
          Type.Literal("unwatch"),
          Type.Literal("undeploy"),
          Type.Literal("run"),
          Type.Literal("trigger"),
        ],
        { description: "Lifecycle action" },
      ),
      ref: Type.Optional(Type.String({ description: "run: task reference" })),
      step: Type.Optional(Type.Boolean({ description: "run: at most one node" })),
      dryRun: Type.Optional(Type.Boolean({ description: "run/trigger: decide without applying effects" })),
      env: envParam,
      tracker: trackerParam,
      webhook: Type.Optional(Type.String({ description: "trigger: webhook name from factory.yaml" })),
      payload: Type.Optional(Type.Record(Type.String(), Type.Unknown(), { description: "trigger: JSON payload" })),
      url: Type.Optional(Type.String({ description: "trigger: receiver base URL; omit to process locally" })),
      now: Type.Optional(Type.Boolean({ description: "stop/restart: do not wait for active runs" })),
      factories: Type.Optional(
        Type.Array(Type.String(), { description: "watch: restrict monitoring to these registered factories; omit to poll every registered factory" }),
      ),
      purge: Type.Optional(
        Type.Boolean({ description: "undeploy: delete the entire state directory (journal, logs, and leased local checkouts)" }),
      ),
      dir: dirParam,
    }),
    async execute(_id, params, signal, onUpdate, ctx) {
      const client = clientFor(ctx, params.dir);
      if (params.action === "run") {
        if (!params.ref) throw new Error("run needs ref");
        onUpdate?.(progress(`running ${params.ref}${params.dryRun ? " (dry-run)" : ""}…`));
        const tick = await client.runTask(params.ref, { step: params.step, dryRun: params.dryRun, env: params.env, tracker: params.tracker }, { signal });
        if (!params.dryRun && rt.settings.watching) void rt.refresh(ctx);
        const usage = extractTickUsage(tick);
        return { ...result(formatTick(tick), tick), ...(usage ? { usage } : {}) };
      }
      if (params.action === "trigger") {
        if (!params.webhook) throw new Error("trigger needs webhook");
        onUpdate?.(progress(`firing webhook ${params.webhook}…`));
        const fired = await client.triggerWebhook(
          params.webhook,
          { payload: params.payload, url: params.url, env: params.env, dryRun: params.dryRun },
          { signal },
        );
        const usage = fired.mode === "local" ? extractTickUsage(fired.tick) : undefined;
        return { ...result(formatTrigger(fired), fired), ...(usage ? { usage } : {}) };
      }
      if (params.action === "status") {
        const status = await client.status({ signal });
        return result(formatStatus(status), status);
      }
      if (params.action === "watch" || params.action === "unwatch") {
        const enabled = params.action === "watch";
        const names = enabled && params.factories?.length ? params.factories : undefined;
        rt.setWatching(ctx, enabled, names);
        return result(
          enabled ? `background factory monitoring started${names ? ` for ${names.join(", ")}` : " for this session"}` : "background factory monitoring stopped for this session",
          { action: params.action, done: true, watching: enabled, ...(names ? { factories: names } : {}) },
        );
      }
      if (params.action === "undeploy") {
        if (params.purge && !ctx.hasUI) {
          return result("refusing undeploy --purge without interactive confirmation (deletes journal, logs, and leased checkouts)", {
            action: params.action,
            done: false,
          });
        }
        if (
          ctx.hasUI &&
          !(await ctx.ui.confirm(
            "Undeploy factory?",
            params.purge
              ? "Deletes the entire state directory, including journal, logs, and any leased local checkouts."
              : "Keeps journal, logs, and leased local checkouts.",
          ))
        ) {
          return result("user declined the undeploy", { action: params.action, done: false });
        }
      }
      onUpdate?.(progress(`${params.action}…`));
      const output =
        params.action === "start"
          ? await client.start()
          : params.action === "stop"
            ? await client.stop({ now: params.now })
            : params.action === "restart"
              ? await client.restart({ now: params.now }, { signal })
              : await client.undeploy({ purge: params.purge });
      if (rt.settings.watching) void rt.refresh(ctx);
      return result(output || `${params.action}: done`, { action: params.action, done: true, output });
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_task_show"),
    label: "Factory task show",
    description:
      "Inspect one go-slop-factory task in detail: stage, labels, body, PR and CI status, comments (including open agent questions), stage history, and runs.",
    promptSnippet: "Show full details, comments, and runs for one go-slop-factory task",
    parameters: Type.Object({
      ref: Type.String({ description: "Task reference, e.g. T-1 or local:T-1" }),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const detail = await clientFor(ctx, params.dir).showTask(params.ref, { env: params.env, tracker: params.tracker });
      return result(JSON.stringify(detail, null, 2), detail);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_task_reply"),
    label: "Factory task reply",
    description:
      "Send a human reply to a go-slop-factory task waiting for answers (works on offline trackers such as sqlite and markdown; wakes waiting stages and factory ask --wait).",
    promptSnippet: "Reply to a go-slop-factory task that asked a question",
    parameters: Type.Object({
      ref: Type.String({ description: "Task reference, e.g. T-1 or local:T-1" }),
      message: Type.String({ description: "The human's answer to record on the task" }),
      author: Type.Optional(Type.String({ description: "Optional comment author override" })),
      resetLimits: Type.Optional(
        Type.Boolean({ description: "Reset the task's usage limits (agent runs, fix rounds, spend) before waking it" }),
      ),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const replied = await clientFor(ctx, params.dir).replyTask(params.ref, params.message, {
        author: params.author,
        resetLimits: params.resetLimits,
        env: params.env,
        tracker: params.tracker,
      });
      if (rt.settings.watching) void rt.refresh(ctx);
      return result(
        `replied ${replied.tracker}/${replied.id} (${replied.queued ? "queued" : "applied"})`,
        replied,
      );
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_open_task"),
    label: "Factory open task",
    description:
      "Lease a go-slop-factory task for local work: prepares its checkout and branch. mode session (default) works on it in this session; mode pane starts pi in a new tmux pane.",
    promptSnippet: "Open a go-slop-factory task locally to work on it by hand",
    parameters: Type.Object({
      ref: Type.String({ description: "Task reference" }),
      mode: Type.Optional(Type.Union([Type.Literal("session"), Type.Literal("pane")], { description: "Where to work (default session)" })),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const task = await openTaskLocally(localWorkDeps(rt, ctx), clientFor(ctx, params.dir), params.ref, {
        env: params.env,
        tracker: params.tracker,
        mode: params.mode ?? "session",
      });
      rt.pi.events?.emit("factory:task-opened", task);
      rt.renderLocal(ctx);
      return result(`opened ${task.tracker}/${task.taskId} in ${task.workDir} on ${task.branch}; outcomes: ${task.outcomes.join(", ") || "none"}`, task);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_task_followup"),
    label: "Factory task followup",
    description:
      "Run a follow-up agent turn for a go-slop-factory task inside its configured executor (host worktree, Docker container, or sandbox), reusing the task container and resuming the latest agent session when available.",
    promptSnippet: "Run a follow-up agent turn inside a task's sandbox or container",
    parameters: Type.Object({
      ref: Type.String({ description: "Task reference, e.g. T-1 or local:T-1" }),
      prompt: Type.String({ description: "Follow-up instructions for the agent" }),
      node: Type.Optional(Type.String({ description: "Workflow node to run as (inferred if omitted)" })),
      agent: Type.Optional(Type.String({ description: "Agent name from factory.yaml (overrides node agent)" })),
      branch: Type.Optional(Type.String({ description: "Branch override" })),
      resume: Type.Optional(Type.Boolean({ description: "Resume the prior agent session when available (default true)" })),
      session: Type.Optional(Type.String({ description: "Explicit agent session ID to resume" })),
      push: Type.Optional(Type.Boolean({ description: "Verify git hygiene and push branch after a successful follow-up" })),
      outcome: Type.Optional(Type.String({ description: "Optional workflow outcome to submit after a successful follow-up" })),
      note: Type.Optional(Type.String({ description: "Optional note for outcome" })),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, signal, onUpdate, ctx) {
      onUpdate?.(progress(`running follow-up on ${params.ref}…`));
      const res = await clientFor(ctx, params.dir).followupTask(
        params.ref,
        params.prompt,
        {
          node: params.node,
          agent: params.agent,
          branch: params.branch,
          resume: params.resume,
          session: params.session,
          push: params.push,
          outcome: params.outcome,
          note: params.note,
          env: params.env,
          tracker: params.tracker,
        },
        { signal },
      );
      if (rt.settings.watching) void rt.refresh(ctx);
      const summary = `followup ${res.tracker}/${res.task_id} (${res.state}${res.resumed ? ", resumed" : ""}${res.pushed ? ", pushed" : ""}${res.container ? `, ${res.container}` : ""})`;
      return result(res.stdout?.trim() ? `${summary}\n${res.stdout.trim()}` : summary, res);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_task_exec"),
    label: "Factory task exec",
    description:
      "Run a command inside a go-slop-factory task's executor workspace (reusing its Docker container or sandbox when checkout: container and reuse: true are configured).",
    promptSnippet: "Run a command inside a task's sandbox, Docker image, or worktree",
    parameters: Type.Object({
      ref: Type.String({ description: "Task reference, e.g. T-1 or local:T-1" }),
      command: Type.Array(Type.String(), { minItems: 1, description: "Command and arguments to execute, e.g. ['git', 'status']" }),
      branch: Type.Optional(Type.String({ description: "Branch override" })),
      push: Type.Optional(Type.Boolean({ description: "Verify git hygiene and push branch after a zero-exit command" })),
      env: envParam,
      tracker: trackerParam,
      dir: dirParam,
    }),
    async execute(_id, params, signal, onUpdate, ctx) {
      onUpdate?.(progress(`executing in ${params.ref}…`));
      const res = await clientFor(ctx, params.dir).execTask(
        params.ref,
        params.command,
        { branch: params.branch, push: params.push, env: params.env, tracker: params.tracker },
        { signal },
      );
      const out = [res.stdout?.trim(), res.stderr?.trim()].filter(Boolean).join("\n");
      const head = `exec ${res.tracker}/${res.task_id} exit=${res.exit_code}${res.container ? ` (${res.container})` : ""}${res.pushed ? " pushed" : ""}`;
      return result(out ? `${head}\n${out}` : head, res);
    },
  });

  rt.pi.registerTool({
    ...factoryTool("factory_handback_task"),
    label: "Factory handback task",
    description: "Hand the locally open go-slop-factory task back: releases the lease, optionally reports an outcome and pushes the branch.",
    promptSnippet: "Hand a locally worked go-slop-factory task back to the factory",
    promptGuidelines: ["Call factory_handback_task with one of the task's valid outcomes once the local work is committed."],
    parameters: Type.Object({
      outcome: Type.Optional(Type.String({ description: "One of the outcomes listed when the task was opened" })),
      note: Type.Optional(Type.String()),
      push: Type.Optional(Type.Boolean({ description: "Push the branch before handing back" })),
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const { task, result: handback } = await handbackTask(localWorkDeps(rt, ctx), clientFor(ctx), params);
      rt.pi.events?.emit("factory:task-handed-back", { task, result: handback });
      rt.renderLocal(ctx);
      if (rt.settings.watching) void rt.refresh(ctx);
      return result(`handed back ${task.tracker}/${task.taskId}${params.outcome ? ` with ${params.outcome}` : ""}`, handback);
    },
  });
}
