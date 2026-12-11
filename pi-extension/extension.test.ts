import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

// Pi supplies typebox at runtime; outside Pi a tiny stand-in keeps tools.ts importable.
const typeboxStub = `export const Type = new Proxy({}, { get: (_, kind) => (...args) => ({ kind, args }) });`;
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "typebox") return { url: `data:text/javascript,${encodeURIComponent(typeboxStub)}`, shortCircuit: true };
    return nextResolve(specifier, context);
  },
});

const { platformAssetName, resolveFactoryBinary, factoryCachePath } = await import("./binary.ts");
const { FactoryClient } = await import("./client.ts");
const { createBoardState, formatStatusBar, formatWidgetLines, renderBoardLines } = await import("./board.ts");
const { formatDoctor, parseCommandArgs, parseTaskLines } = await import("./commands.ts");
const { LOCAL_TASK_ENTRY, restoreActiveLocalTask } = await import("./local-work.ts");
const { createFactoryExtension, OVERVIEW_POLL_MS, seedGithubToken } = await import("./index.ts");

type ExecCall = { command: string; args: string[] };

test("seedGithubToken copies the gh token once and keeps an existing one", async () => {
  const calls: string[][] = [];
  const env: NodeJS.ProcessEnv = {};
  await seedGithubToken(async (_command, args) => {
    calls.push(args);
    return { code: 0, stdout: " tok-123 \n" };
  }, env);
  assert.deepEqual(calls, [["auth", "token"]]);
  assert.equal(env.GH_TOKEN, "tok-123");
  await seedGithubToken(async () => {
    throw new Error("must not run when the token is already set");
  }, env);
  assert.equal(env.GH_TOKEN, "tok-123");
});

test("seedGithubToken leaves the token unset when gh fails", async () => {
  const env: NodeJS.ProcessEnv = {};
  await seedGithubToken(async () => ({ code: 1 }), env);
  assert.equal(env.GH_TOKEN, undefined);
  await seedGithubToken(async () => {
    throw new Error("gh is missing");
  }, env);
  assert.equal(env.GH_TOKEN, undefined);
});

/** CLI args after the global flags. */
function afterJson(args: string[] | undefined): string[] {
  return args ? args.slice(args.indexOf("--json") + 1) : [];
}

function tempDir(): string {
  return mkdtempSync(join(tmpdir(), "factory-pi-test-"));
}

function executable(path: string, content = "#!/bin/sh\n"): string {
  mkdirSync(join(path, ".."), { recursive: true });
  writeFileSync(path, content);
  chmodSync(path, 0o755);
  return path;
}

const overview = {
  generated_at: "2026-12-08T10:00:00Z",
  factories: [
    {
      name: "slop",
      dir: "/work/slop",
      surface: "local",
      status: { surface: "local", deployed: true, running: true, active_runs: 1 },
      tasks: {
        stages: [
          { stage: "backlog", kind: "waiting", tasks: [{ tracker: "gh", id: "12", environment: "prod", title: "Fix login", stage: "backlog", labels: [], stage_age_minutes: 5, overdue: true }] },
          { stage: "review", kind: "agent", tasks: [] },
        ],
        total: 1,
        overdue: 1,
        errors: [],
      },
    },
    { name: "docs", dir: "/work/docs", surface: "air", status: { surface: "air", deployed: false, running: false, active_runs: 0 }, tasks: { stages: [], total: 0, overdue: 0, errors: null } },
  ],
};

const opened = {
  factory: "slop",
  environment: "prod",
  task: { id: "12", tracker: "gh", title: "Fix login", stage: "backlog" },
  root_dir: "/ws/12",
  work_dir: "/ws/12/repo",
  repo_dirs: { repo: "/ws/12/repo" },
  branch: "factory/12",
  eligible_node: "implement",
  outcomes: ["done", "blocked"],
  lease_id: "lease-1",
};

test("platformAssetName maps Node platforms to Go release assets", () => {
  assert.equal(platformAssetName("darwin", "arm64"), "factory-darwin-arm64");
  assert.equal(platformAssetName("linux", "x64"), "factory-linux-amd64");
  assert.throws(() => platformAssetName("win32", "x64"), /no factory release/);
  assert.throws(() => platformAssetName("aix", "ppc64"), /no factory release/);
});

test("resolveFactoryBinary prefers FACTORY_BIN, then package binary, then PATH", async () => {
  const root = tempDir();
  const envBin = executable(join(root, "custom", "factory"));
  const base = { packageRoot: root, version: "0.1.0", homeDir: root, platform: "darwin" as const };
  assert.deepEqual(await resolveFactoryBinary({ ...base, env: { FACTORY_BIN: envBin } }), { path: envBin, source: "env" });
  await assert.rejects(resolveFactoryBinary({ ...base, env: { FACTORY_BIN: join(root, "missing") } }), /FACTORY_BIN/);

  const pathDir = join(root, "pathbin");
  const onPath = executable(join(pathDir, "factory"));
  mkdirSync(join(root, "factory"), { recursive: true });
  assert.deepEqual(await resolveFactoryBinary({ ...base, env: { PATH: pathDir } }), { path: onPath, source: "path" });

  const packaged = executable(join(root, "bin", "factory"));
  assert.deepEqual(await resolveFactoryBinary({ ...base, env: { PATH: pathDir } }), { path: packaged, source: "package" });
});

test("resolveFactoryBinary builds from source with CGO disabled and then reuses the cache", async () => {
  const root = tempDir();
  const home = tempDir();
  executable(join(root, "cmd", "factory", "main.go"), "package main\n");
  const goDir = join(root, "gobin");
  const goBin = executable(join(goDir, "go"));
  const builds: { command: string; args: string[]; cwd: string; cgo?: string }[] = [];
  const opts = {
    packageRoot: root,
    version: "0.1.0",
    homeDir: home,
    platform: "linux" as const,
    env: { PATH: goDir },
    buildExec: async (command: string, args: string[], o: { cwd: string; env: NodeJS.ProcessEnv }) => {
      builds.push({ command, args, cwd: o.cwd, cgo: o.env.CGO_ENABLED });
      writeFileSync(args[2], "binary");
      return { code: 0, stderr: "" };
    },
  };
  const target = factoryCachePath(home, "0.1.0");
  assert.deepEqual(await resolveFactoryBinary(opts), { path: target, source: "build" });
  assert.equal(builds.length, 1);
  assert.equal(builds[0].command, goBin);
  assert.deepEqual(builds[0].args.filter((a) => !a.includes(".tmp-")), ["build", "-o", "./cmd/factory"]);
  assert.equal(builds[0].cwd, root);
  assert.equal(builds[0].cgo, "0");
  assert.equal(readFileSync(target, "utf8"), "binary");
  assert.deepEqual(await resolveFactoryBinary(opts), { path: target, source: "cache" });
  assert.equal(builds.length, 1);

  const failing = { ...opts, homeDir: tempDir(), buildExec: async () => ({ code: 2, stderr: "syntax error" }) };
  await assert.rejects(resolveFactoryBinary(failing), /go build .* failed \(exit 2\): syntax error/);
  assert.equal(existsSync(factoryCachePath(failing.homeDir, "0.1.0")), false);
});

test("resolveFactoryBinary downloads the release asset and checks its SHA-256", async () => {
  const bytes = Buffer.from("release-binary");
  const sha = createHash("sha256").update(bytes).digest("hex");
  const urls: string[] = [];
  const fetchFn = (async (url: string) => {
    urls.push(url);
    if (url.endsWith(".sha256")) return new Response(`${sha}  factory-darwin-arm64\n`);
    return new Response(bytes);
  }) as typeof fetch;
  const home = tempDir();
  const base = { packageRoot: tempDir(), version: "0.1.0", platform: "darwin" as const, arch: "arm64", fetchFn };
  const got = await resolveFactoryBinary({ ...base, homeDir: home, env: { PATH: "" } });
  assert.equal(got.source, "download");
  assert.equal(readFileSync(got.path, "utf8"), "release-binary");
  assert.equal(urls[0], "https://github.com/zaharchenko-evgeny/go-slop-factory/releases/download/v0.1.0/factory-darwin-arm64");

  await assert.rejects(
    resolveFactoryBinary({ ...base, homeDir: tempDir(), env: { PATH: "", FACTORY_BIN_SHA256: "00" } }),
    /checksum mismatch/,
  );
});

function fakeClient(respond: (args: string[]) => { stdout?: string; stderr?: string; code?: number }, surface?: string) {
  const calls: ExecCall[] = [];
  const client = new FactoryClient({
    bin: async () => "/bin/factory",
    dir: "/work/slop",
    surface,
    exec: async (command, args) => {
      calls.push({ command, args });
      const r = respond(args.slice(args.indexOf("--json") + 1));
      return { stdout: r.stdout ?? "", stderr: r.stderr ?? "", code: r.code ?? 0 };
    },
  });
  return { client, calls };
}

test("FactoryClient puts global flags first and parses JSON", async () => {
  const status = { surface: "air", deployed: true, running: false, active_runs: 0 };
  const { client, calls } = fakeClient(() => ({ stdout: JSON.stringify(status) }), "air");
  assert.deepEqual(await client.status(), status);
  assert.deepEqual(calls[0], { command: "/bin/factory", args: ["-C", "/work/slop", "--surface", "air", "--json", "status"] });

  await client.deploy({ plan: true });
  await client.handbackTask("12", { outcome: "done", note: "ok", push: true, env: "prod", tracker: "gh" });
  await client.openTask("12", { env: "prod" });
  await client.listTasks({ stage: "backlog" });
  await client.attachTask("PROJ-1", { stage: "ready" });
  assert.deepEqual(
    calls.slice(1).map((c) => c.args.slice(5)),
    [
      ["deploy", "--plan"],
      ["task", "handback", "12", "--outcome", "done", "--note", "ok", "--push", "--env", "prod", "--tracker", "gh"],
      ["task", "open", "12", "--env", "prod"],
      ["task", "list", "--stage", "backlog"],
      ["task", "attach", "PROJ-1", "--stage", "ready"],
    ],
  );
});

test("FactoryClient submits one task as flags and several as a batch file", async () => {
  let batch: unknown;
  const { client, calls } = fakeClient((args) => {
    const i = args.indexOf("--batch");
    if (i >= 0) batch = JSON.parse(readFileSync(args[i + 1], "utf8"));
    return { stdout: JSON.stringify({ created: [{ tracker: "sqlite", id: "1", title: "A", stage: "backlog" }] }) };
  });
  await client.submitTasks([{ title: "A", body: "B", labels: ["x", "y"] }], { env: "local", stage: "ready" });
  assert.deepEqual(afterJson(calls[0].args), ["task", "submit", "--title", "A", "--body", "B", "--stage", "ready", "--env", "local", "--labels", "x,y"]);

  const tasks = [{ title: "A" }, { title: "B", body: "b" }];
  await client.submitTasks(tasks, { tracker: "sqlite" });
  assert.deepEqual(batch, tasks);
  const args = afterJson(calls[1].args);
  assert.deepEqual([...args.slice(0, 3), ...args.slice(4)], ["task", "submit", "--batch", "--tracker", "sqlite"]);
  assert.equal(existsSync(args[3]), false, "batch file is removed");
  await assert.rejects(client.submitTasks([]), /no tasks/);
});

test("FactoryClient reports CLI failures and bad JSON readably", async () => {
  const failing = fakeClient(() => ({ code: 1, stderr: "factory: no factory.yaml in /work/slop\n" }));
  await assert.rejects(failing.client.doctor(), { message: "factory doctor failed (exit 1): no factory.yaml in /work/slop" });
  const garbage = fakeClient(() => ({ stdout: "not json" }));
  await assert.rejects(garbage.client.overview(), /returned invalid JSON/);
  const text = fakeClient(() => ({ stdout: "started pid 42\n" }));
  assert.equal(await text.client.start(), "started pid 42");
  assert.deepEqual(afterJson(text.calls[0].args), ["start", "--background"]);
});

test("board formatters summarize factories and tasks", () => {
  assert.equal(formatStatusBar(undefined), undefined);
  assert.equal(formatStatusBar(overview), "factory 1/2 running · 1 tasks · 1 overdue");
  assert.deepEqual(formatWidgetLines(overview), [
    "● slop [local] running · 1 tasks · 1 overdue",
    "  backlog 1",
    "○ docs [air] stopped · 0 tasks",
  ]);
  assert.deepEqual(formatWidgetLines(overview, 1).at(-1), "  … 1 more (/factory board)");

  const lines = renderBoardLines({ ...createBoardState(overview), mode: { kind: "browse", focus: "tasks" } }, 200);
  assert.ok(lines.includes("• ● slop [local] running · 1 tasks · 1 overdue"));
  assert.ok(lines.includes("  › gh/12 Fix login (overdue)"));
  assert.ok(lines.some((l) => l.includes("o open locally")));
  assert.ok(renderBoardLines(createBoardState(overview), 20).every((l) => l.length <= 20));
  assert.ok(renderBoardLines(createBoardState(), 80)[0].includes("loading"));
});

test("command argument parsing and multi-task lines", () => {
  assert.deepEqual(parseCommandArgs(`submit "Fix login" --body 'two words' --labels=a,b --push`), {
    positional: ["submit", "Fix login"],
    flags: { body: "two words", labels: "a,b", push: true },
  });
  assert.deepEqual(parseCommandArgs("open 12 --pane --env prod").flags, { pane: true, env: "prod" });
  assert.deepEqual(parseTaskLines("A\n# comment\n\nB | body | more"), [{ title: "A" }, { title: "B", body: "body | more" }]);
  assert.equal(formatDoctor({ factory: "slop", surface: "local", ok: true, findings: null }), "slop [local]: ok");
});

test("restoreActiveLocalTask takes the last entry and honours handback", () => {
  const task = { taskId: "12" };
  const entries = [
    { type: "custom", customType: LOCAL_TASK_ENTRY, data: { task } },
    { type: "message" },
  ];
  assert.deepEqual(restoreActiveLocalTask(entries), task);
  assert.equal(restoreActiveLocalTask([...entries, { type: "custom", customType: LOCAL_TASK_ENTRY, data: { task: null } }]), undefined);
});

function fakePi(respond: (args: string[]) => unknown) {
  const handlers = new Map<string, ((event: any, ctx: any) => unknown)[]>();
  const tools = new Map<string, any>();
  const commands = new Map<string, any>();
  const entries: { type: string; customType: string; data: unknown }[] = [];
  const execCalls: string[][] = [];
  const shortcuts = new Map<string, any>();
  const emitted: { channel: string; data: unknown }[] = [];
  const sentMessages: { message: any; options: any }[] = [];
  const listeners = new Map<string, ((data: unknown) => void)[]>();
  const events = {
    emit: (channel: string, data: unknown) => {
      emitted.push({ channel, data });
      for (const l of listeners.get(channel) ?? []) l(data);
    },
    on: (channel: string, handler: (data: unknown) => void) => {
      listeners.set(channel, [...(listeners.get(channel) ?? []), handler]);
      return () => listeners.set(channel, (listeners.get(channel) ?? []).filter((l) => l !== handler));
    },
  };
  const pi = {
    events,
    on: (name: string, handler: (event: any, ctx: any) => unknown) => handlers.set(name, [...(handlers.get(name) ?? []), handler]),
    registerTool: (tool: any) => tools.set(tool.name, tool),
    registerCommand: (name: string, command: any) => commands.set(name, command),
    registerShortcut: (key: string, options: any) => shortcuts.set(key, options),
    appendEntry: (customType: string, data: unknown) => entries.push({ type: "custom", customType, data }),
    sendMessage: (message: any, options?: any) => sentMessages.push({ message, options }),
    exec: async (_command: string, args: string[]) => {
      execCalls.push(args);
      return { stdout: JSON.stringify(respond(args.slice(args.indexOf("--json") + 1))), stderr: "", code: 0, killed: false };
    },
  };
  const emit = async (name: string, event: unknown, ctx: unknown) => {
    let last: unknown;
    for (const h of handlers.get(name) ?? []) last = await h(event, ctx);
    return last;
  };
  return { pi, tools, commands, shortcuts, entries, execCalls, emitted, sentMessages, emit };
}

function fakeCtx(branch: unknown[]) {
  const status = new Map<string, unknown>();
  const widgets = new Map<string, unknown>();
  const notes: { message: string; level?: string }[] = [];
  const confirms: string[] = [];
  const autocomplete: ((current: any) => any)[] = [];
  const working: (string | undefined)[] = [];
  const state = { confirmAnswer: true };
  return {
    status,
    widgets,
    notes,
    confirms,
    autocomplete,
    working,
    state,
    ctx: {
      cwd: "/work/slop",
      hasUI: true,
      mode: "tui",
      sessionManager: { getBranch: () => branch },
      ui: {
        setStatus: (key: string, value: unknown) => status.set(key, value),
        setWidget: (key: string, value: unknown) => widgets.set(key, value),
        notify: (message: string, level?: string) => void notes.push({ message, level }),
        confirm: async (title: string) => {
          confirms.push(title);
          return state.confirmAnswer;
        },
        addAutocompleteProvider: (factory: (current: any) => any) => void autocomplete.push(factory),
        setWorkingMessage: (message?: string) => void working.push(message),
      } as Record<string, any>,
    },
  };
}

test("extension stays idle on session_start and polls only when watch is requested", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  assert.deepEqual([...fake.commands.keys()], ["factory"]);
  assert.deepEqual([...fake.tools.keys()].sort(), [
    "factory_configure",
    "factory_deploy",
    "factory_handback_task",
    "factory_lifecycle",
    "factory_open_task",
    "factory_overview",
    "factory_submit_task",
    "factory_task_exec",
    "factory_task_followup",
    "factory_task_reply",
    "factory_task_show",
  ]);
  assert.equal(fake.execCalls.length, 0, "nothing runs at load time");

  const { ctx, status, widgets } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);
  await new Promise((r) => setTimeout(r, 25));
  assert.equal(fake.execCalls.length, 0, "must not poll automatically on session_start");
  assert.equal(status.get("factory"), undefined);
  assert.equal(widgets.get("factory"), undefined);

  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 30));
  assert.ok(fake.execCalls.length >= 2, "initial refresh plus polling after watch");
  assert.equal(status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue");
  assert.deepEqual((widgets.get("factory") as string[])[0], "● slop [local] running · 1 tasks · 1 overdue");

  await fake.tools.get("factory_lifecycle").execute("w2", { action: "unwatch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(status.get("factory"), undefined, "unwatch hides status bar");
  assert.equal(widgets.get("factory"), undefined, "unwatch hides widget");
  const calls = fake.execCalls.length;
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(fake.execCalls.length, calls, "polling stopped after unwatch");

  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
});

test("watch with factories polls only that subset and persists it", async () => {
  const healthy = { generated_at: overview.generated_at, factories: overview.factories.filter((f) => f.name === "slop") };
  const calls: string[][] = [];
  const fake = fakePi((args) => {
    calls.push(args);
    return args.includes("--only") ? healthy : overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, status, widgets } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);

  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch", factories: ["slop"] }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 30));
  assert.ok(fake.execCalls.length >= 2, "initial refresh plus polling");
  for (const call of fake.execCalls) {
    assert.deepEqual(call.slice(call.indexOf("overview")), ["overview", "--only", "slop"], "every poll narrows to the chosen factory");
  }
  assert.equal(status.get("factory"), "factory 1/1 running · 1 tasks · 1 overdue", "status omits the unwatched factory");
  assert.ok(!(widgets.get("factory") as string[]).some((line) => line.includes("docs")), "widget omits the unwatched factory");
  assert.deepEqual(fake.entries.at(-1)?.data.factories, ["slop"]);

  await fake.tools.get("factory_lifecycle").execute("w2", { action: "unwatch" }, undefined, undefined, ctx);
  const before = fake.execCalls.length;
  await fake.tools.get("factory_lifecycle").execute("w3", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(fake.execCalls.length > before, "plain watch resumes polling");
  const resumed = fake.execCalls.at(-1)!;
  assert.deepEqual(resumed.slice(resumed.indexOf("overview")), ["overview"], "plain watch returns to the full registry");
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
});

test("overview poll defaults to 60s and pollMs overrides it", async () => {
  assert.equal(OVERVIEW_POLL_MS, 60_000);
  const slow = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory" })(slow.pi as any);
  const first = fakeCtx([]);
  await slow.emit("session_start", { reason: "startup" }, first.ctx);
  await slow.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, first.ctx);
  await new Promise((r) => setTimeout(r, 80));
  assert.equal(slow.execCalls.length, 1, "the default poll is one minute");
  await slow.emit("session_shutdown", { reason: "quit" }, first.ctx);

  const fast = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fast.pi as any);
  const second = fakeCtx([]);
  await fast.emit("session_start", { reason: "startup" }, second.ctx);
  await fast.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, second.ctx);
  await new Promise((r) => setTimeout(r, 30));
  assert.ok(fast.execCalls.length >= 2, "pollMs overrides the default");
  await fast.emit("session_shutdown", { reason: "quit" }, second.ctx);
});

test("a headless watch paints nothing and stops polling until a UI context exists", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, status, widgets } = fakeCtx([]);
  const headless = { ...ctx, hasUI: false };
  await fake.emit("session_start", { reason: "startup" }, headless);
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, headless);
  await new Promise((r) => setTimeout(r, 25));
  assert.equal(fake.execCalls.length, 1, "one refresh caches the overview, the headless timer polls nothing");
  assert.equal(status.get("factory"), undefined);
  assert.equal(widgets.get("factory"), undefined);
});

test("a watch started headless paints on the next UI context", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const headlessSession = fakeCtx([]);
  const headless = { ...headlessSession.ctx, hasUI: false };
  await fake.emit("session_start", { reason: "startup" }, headless);
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, headless);
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(headlessSession.status.get("factory"), undefined, "no UI, nothing painted");

  const ui = fakeCtx(fake.entries);
  await fake.emit("session_start", { reason: "resume" }, ui.ctx);
  await new Promise((r) => setTimeout(r, 25));
  assert.equal(ui.status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue");
  assert.deepEqual((ui.widgets.get("factory") as string[])[0], "● slop [local] running · 1 tasks · 1 overdue");
  await fake.emit("session_shutdown", { reason: "quit" }, ui.ctx);
});

test("a watch from a headless turn paints through the session's UI context", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const ui = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ui.ctx);
  const headless = { ...ui.ctx, hasUI: false };
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, headless);
  await new Promise((r) => setTimeout(r, 25));
  assert.equal(ui.status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue");
  assert.ok(Array.isArray(ui.widgets.get("factory")));
  await fake.emit("session_shutdown", { reason: "quit" }, ui.ctx);
});

test("a failed poll keeps the last overview with a stale marker until a clean poll", async () => {
  let failing = false;
  const fake = fakePi(() => {
    if (failing) throw new Error("lookup api.github.com: no such host");
    return overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, status, widgets } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue");

  failing = true;
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue · stale <1m");
  assert.ok(
    (widgets.get("factory") as string[]).some((line) => line.includes("lookup api.github.com: no such host") && line.includes("stale")),
    "the widget names the failure beside the stale snapshot",
  );

  failing = false;
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue", "a clean poll clears the stale marker");
  assert.ok(!(widgets.get("factory") as string[]).some((line) => line.includes("stale")));
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
});

test("a stopped daemon shows its last known task count and snapshot age", async () => {
  const running = overview.factories[0];
  const stopped = {
    ...running,
    status: { surface: "local", deployed: true, running: false, active_runs: 0 },
    tasks: { stages: [], total: 0, overdue: 0, errors: null },
  };
  const polls: unknown[] = [overview, { ...overview, factories: [stopped, overview.factories[1]] }, { ...overview, factories: [stopped, overview.factories[1]] }];
  let poll = 0;
  const fake = fakePi((args) => (args[0] === "overview" ? polls[Math.min(poll++, polls.length - 1)] : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, widgets } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 40));
  assert.match(String((widgets.get("factory") as string[])[0]), /^○ slop \[local\] deployed · 1 tasks \(last seen <1m ago\)$/);
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
});

test("watch after unwatch paints status and widget again in the same session", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, status, widgets } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);
  const lifecycle = fake.tools.get("factory_lifecycle");
  await lifecycle.execute("w1", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 20));
  await lifecycle.execute("w2", { action: "unwatch" }, undefined, undefined, ctx);
  assert.equal(status.get("factory"), undefined);
  assert.equal(widgets.get("factory"), undefined);

  await lifecycle.execute("w3", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(status.get("factory"), "factory 1/2 running · 1 tasks · 1 overdue");
  assert.deepEqual((widgets.get("factory") as string[])[0], "● slop [local] running · 1 tasks · 1 overdue");
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
});

test("one tasks.errors entry wakes the agent once and not again after a clean poll", async () => {
  const base = overview.factories[0];
  const errored = { ...overview, factories: [{ ...base, tasks: { ...base.tasks, errors: ["lookup api.github.com: no such host"] } }, overview.factories[1]] };
  const polls: unknown[] = [overview, errored, errored, overview, overview];
  let poll = 0;
  const fake = fakePi((args) => (args[0] === "overview" ? polls[Math.min(poll++, polls.length - 1)] : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx } = fakeCtx([]);
  await fake.emit("session_start", { reason: "startup" }, ctx);
  await fake.tools.get("factory_lifecycle").execute("w1", { action: "watch" }, undefined, undefined, ctx);
  await new Promise((r) => setTimeout(r, 60));
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
  const wakes = fake.sentMessages.filter((m) => String(m.message.content).includes("ERROR"));
  assert.equal(wakes.length, 1, "one wake for the error, none while it repeats or after the clean poll");
  assert.equal(fake.sentMessages.length, 1);
});

test("open/handback tools persist the local task and drive before_agent_start injection", async () => {
  const fake = fakePi((args) => {
    if (args[0] === "task" && args[1] === "open") return opened;
    if (args[0] === "task" && args[1] === "handback") return { released: true, pushed: true, head_sha: "abc" };
    return overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx, widgets } = fakeCtx([]);
  const start = { messageType: "user", prompt: "go", systemPrompt: "BASE" };
  assert.equal(await fake.emit("before_agent_start", start, ctx), undefined);

  await fake.tools.get("factory_open_task").execute("t1", { ref: "12", env: "prod" }, undefined, undefined, ctx);
  assert.deepEqual(afterJson(fake.execCalls.find((a) => a.includes("open"))), ["task", "open", "12", "--env", "prod"]);
  assert.equal(fake.entries.at(-1)?.customType, LOCAL_TASK_ENTRY);
  assert.ok((widgets.get("factory-local-task") as string[])[0].includes("gh/12"));

  const injected = (await fake.emit("before_agent_start", start, ctx)) as { systemPrompt: string };
  assert.ok(injected.systemPrompt.startsWith("BASE\n\n"));
  assert.match(injected.systemPrompt, /Work directory: \/ws\/12\/repo/);
  assert.match(injected.systemPrompt, /Branch: factory\/12/);
  assert.match(injected.systemPrompt, /Valid outcomes: done, blocked/);

  await assert.rejects(
    fake.tools.get("factory_handback_task").execute("t2", { outcome: "nope" }, undefined, undefined, ctx),
    /not one of: done, blocked/,
  );
  await fake.tools.get("factory_handback_task").execute("t3", { outcome: "done", push: true }, undefined, undefined, ctx);
  assert.deepEqual(afterJson(fake.execCalls.find((a) => a.includes("handback"))), [
    "task", "handback", "12", "--outcome", "done", "--push", "--env", "prod", "--tracker", "gh",
  ]);
  assert.deepEqual(fake.entries.at(-1)?.data, { task: null });
  assert.equal(await fake.emit("before_agent_start", start, ctx), undefined);

  // A restarted session restores the task from the persisted entry.
  const restarted = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(restarted.pi as any);
  const persisted = fake.entries.filter((e) => e.customType === LOCAL_TASK_ENTRY).slice(0, 1);
  const second = fakeCtx(persisted);
  await restarted.emit("session_start", { reason: "resume" }, { ...second.ctx, hasUI: false });
  const again = (await restarted.emit("before_agent_start", start, second.ctx)) as { systemPrompt: string };
  assert.match(again.systemPrompt, /factory task gh\/12/i);
});

test("factory_deploy only plans by default", async () => {
  const fake = fakePi(() => ({ surface: "local", items: [{ action: "create", kind: "stage", name: "backlog" }] }));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory" })(fake.pi as any);
  const { ctx } = fakeCtx([]);
  const res = await fake.tools.get("factory_deploy").execute("d1", {}, undefined, undefined, ctx);
  assert.equal(res.details.applied, false);
  assert.deepEqual(fake.execCalls.map(afterJson), [["deploy", "--plan"]]);
  const applied = await fake.tools.get("factory_deploy").execute("d2", { planOnly: false }, undefined, undefined, ctx);
  assert.equal(applied.details.applied, true);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["deploy"]);
});

const tick = {
  event: { key: "k", kind: "webhook", environment: "main" },
  facts: { task: { id: "T-1", tracker: "local", title: "A", stage: "in-dev" } },
  traces: [],
  effects: [{ key: "e", kind: "run.start", target: { kind: "task", id: "T-1" }, args: { node: "ship" } }],
  applied: 0,
  dry_run: true,
};

test("FactoryClient runTask and triggerWebhook build run/trigger argv", async () => {
  const { client, calls } = fakeClient(() => ({ stdout: JSON.stringify(tick) }));
  assert.deepEqual(await client.runTask("T-1", { step: true, dryRun: true, env: "main", tracker: "local" }), tick);
  await client.runTask("T-2");
  await client.triggerWebhook("ci", { payload: { sha: "abc" }, url: "http://hooks", env: "main", dryRun: true });
  await client.triggerWebhook("ci");
  assert.deepEqual(calls.map((c) => afterJson(c.args)), [
    ["run", "T-1", "--step", "--dry-run", "--env", "main", "--tracker", "local"],
    ["run", "T-2"],
    ["trigger", "ci", "--payload", '{"sha":"abc"}', "--url", "http://hooks", "--env", "main", "--dry-run"],
    ["trigger", "ci", "--local"],
  ]);
});

const localTrigger = { mode: "local", webhook: "ci", tick };
const remoteTrigger = { mode: "remote", webhook: "ci", status: 202, response: { accepted: true } };

test("factory_lifecycle run and trigger actions call the CLI and summarize the tick", async () => {
  const fake = fakePi((args) => (args[0] === "run" ? tick : args[0] === "trigger" ? (args.includes("--url") ? remoteTrigger : localTrigger) : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx } = fakeCtx([]);
  const lifecycle = fake.tools.get("factory_lifecycle");

  const ran = await lifecycle.execute("r1", { action: "run", ref: "T-1", step: true, dryRun: true, env: "main" }, undefined, undefined, ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["run", "T-1", "--step", "--dry-run", "--env", "main"]);
  assert.equal(ran.content[0].text, 'dry-run 0/1 effects · local/T-1 [in-dev]\n  run.start {"node":"ship"}');
  assert.deepEqual(ran.details, tick);

  const fired = await lifecycle.execute("t1", { action: "trigger", webhook: "ci", payload: { k: "v" }, dryRun: true }, undefined, undefined, ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["trigger", "ci", "--payload", '{"k":"v"}', "--local", "--dry-run"]);
  assert.equal(fired.content[0].text, ran.content[0].text);
  assert.deepEqual(fired.details, localTrigger);

  const posted = await lifecycle.execute("t3", { action: "trigger", webhook: "ci", url: "http://hooks" }, undefined, undefined, ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["trigger", "ci", "--url", "http://hooks"]);
  assert.equal(posted.content[0].text, `ci: HTTP 202\n${JSON.stringify({ accepted: true }, null, 2)}`);

  await assert.rejects(lifecycle.execute("r2", { action: "run" }, undefined, undefined, ctx), /run needs ref/);
  await assert.rejects(lifecycle.execute("t2", { action: "trigger" }, undefined, undefined, ctx), /trigger needs webhook/);
});

test("/factory run and /factory trigger parse flags into CLI calls", async () => {
  const fake = fakePi((args) => (args[0] === "run" ? tick : args[0] === "trigger" ? (args.includes("--url") ? remoteTrigger : localTrigger) : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx } = fakeCtx([]);
  const notes: string[] = [];
  ctx.ui.notify = (message: string) => void notes.push(message);
  const factory = fake.commands.get("factory");

  assert.deepEqual(parseCommandArgs("run T-1 --dry-run --step --env prod").flags, { "dry-run": true, step: true, env: "prod" });
  await factory.handler("run T-1 --dry-run --step --env prod --tracker gh", ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["run", "T-1", "--step", "--dry-run", "--env", "prod", "--tracker", "gh"]);
  assert.match(notes.at(-1) ?? "", /^dry-run 0\/1 effects/);

  await factory.handler(`trigger ci --payload '{"sha": "abc"}' --url http://hooks`, ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["trigger", "ci", "--payload", '{"sha":"abc"}', "--url", "http://hooks"]);
  assert.equal(notes.at(-1), `ci: HTTP 202\n${JSON.stringify({ accepted: true }, null, 2)}`);

  await factory.handler("trigger ci --dry-run", ctx);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["trigger", "ci", "--local", "--dry-run"]);
  assert.match(notes.at(-1) ?? "", /^dry-run 0\/1 effects/);

  const calls = fake.execCalls.length;
  await factory.handler("trigger ci --payload not-json", ctx);
  assert.equal(fake.execCalls.length, calls, "bad JSON never reaches the CLI");
  assert.match(notes.at(-1) ?? "", /JSON/);
});

const FACTORY_TOOLS = [
  "factory_configure",
  "factory_deploy",
  "factory_submit_task",
  "factory_overview",
  "factory_lifecycle",
  "factory_task_show",
  "factory_task_reply",
  "factory_task_followup",
  "factory_task_exec",
  "factory_open_task",
  "factory_handback_task",
];

const plainTheme = { fg: (_color: string, text: string) => text, bold: (text: string) => text };

test("every factory tool declares the factory namespace and its own renderers", () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  for (const name of FACTORY_TOOLS) {
    const tool = fake.tools.get(name);
    assert.equal(tool.namespace?.name, "factory", name);
    assert.equal(typeof tool.renderCall, "function", name);
    assert.equal(typeof tool.renderResult, "function", name);
    const header = tool.renderCall({ ref: "T-1" }, plainTheme, {}).render(200).join("\n");
    assert.match(header, new RegExp(name));
  }
});

test("factory_lifecycle run attaches Pi usage from the run facts and reports progress", async () => {
  const withUsage = { ...tick, dry_run: false, applied: 1, facts: { ...tick.facts, run: { cost_usd: 0.04, tokens_in: 1000, tokens_out: 200 } } };
  let reply: unknown = withUsage;
  const fake = fakePi((args) => (args[0] === "run" ? reply : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx } = fakeCtx([]);
  const updates: unknown[] = [];
  const lifecycle = fake.tools.get("factory_lifecycle");

  const ran = await lifecycle.execute("r1", { action: "run", ref: "T-1" }, undefined, (u: unknown) => updates.push(u), ctx);
  assert.deepEqual(ran.usage, {
    input: 1000,
    output: 200,
    cacheRead: 0,
    cacheWrite: 0,
    totalTokens: 1200,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0.04 },
  });
  assert.equal(updates.length, 1);
  assert.match((updates[0] as any).content[0].text, /running T-1/);

  reply = tick;
  const bare = await lifecycle.execute("r2", { action: "run", ref: "T-1", dryRun: true }, undefined, undefined, ctx);
  assert.equal("usage" in bare, false);
});

test("factory_open_task pane mode delegates to subagent_interactive and emits local task events", async () => {
  const fake = fakePi((args) => {
    if (args[0] === "task" && args[1] === "open") return opened;
    if (args[0] === "task" && args[1] === "handback") return { released: true };
    return overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx, status, widgets, working } = fakeCtx([]);
  const executed: { name: string; args: Record<string, unknown> }[] = [];
  const toolCtx = {
    ...ctx,
    tools: ["read", "subagent_interactive"],
    executeTool: async (name: string, args: Record<string, unknown>) => {
      executed.push({ name, args });
      return { content: [], details: { id: "sub-1" } };
    },
  };

  const res = await fake.tools.get("factory_open_task").execute("o1", { ref: "12", mode: "pane" }, undefined, undefined, toolCtx);
  assert.equal(executed.length, 1);
  assert.equal(executed[0].name, "subagent_interactive");
  assert.equal(executed[0].args.cwd, "/ws/12/repo");
  assert.equal(res.details.backend, "subagent_interactive");
  assert.equal(res.details.subagentId, "sub-1");
  assert.equal(fake.execCalls.some((a) => a[0] === "split-window"), false, "no tmux pane");
  assert.ok((widgets.get("factory-local-task") as string[])[0].includes("subagent sub-1"));
  assert.equal(status.get("factory"), "local gh/12");
  assert.equal(working.at(-1), "local gh/12");
  assert.deepEqual(fake.emitted.filter((e) => e.channel === "factory:task-opened").map((e) => (e.data as any).taskId), ["12"]);

  await fake.tools.get("factory_handback_task").execute("h1", { outcome: "done" }, undefined, undefined, toolCtx);
  const handedBack = fake.emitted.find((e) => e.channel === "factory:task-handed-back")?.data as any;
  assert.equal(handedBack.task.taskId, "12");
  assert.deepEqual(handedBack.result, { released: true });
  assert.equal(widgets.get("factory-local-task"), undefined);
  assert.equal(working.at(-1), undefined);
});

test("tool_call guardrail asks before write/edit outside the local task checkout", async () => {
  const fake = fakePi((args) => (args[0] === "task" && args[1] === "open" ? opened : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx, confirms, state } = fakeCtx([]);
  const outside = { type: "tool_call", toolCallId: "c1", toolName: "write", input: { path: "src/x.ts", content: "" } };
  assert.equal(await fake.emit("tool_call", outside, ctx), undefined, "no local task, no guardrail");
  assert.equal(confirms.length, 0);

  await fake.tools.get("factory_open_task").execute("o1", { ref: "12" }, undefined, undefined, ctx);

  state.confirmAnswer = false;
  const blocked = (await fake.emit("tool_call", outside, ctx)) as { block: boolean; reason: string };
  assert.equal(blocked.block, true);
  assert.match(blocked.reason, /\/ws\/12\/repo/);
  assert.equal(confirms.length, 1);

  state.confirmAnswer = true;
  assert.equal(await fake.emit("tool_call", { ...outside, toolName: "edit" }, ctx), undefined);
  assert.equal(confirms.length, 2);

  const inside = { ...outside, toolName: "edit", input: { path: "/ws/12/repo/src/x.ts" } };
  assert.equal(await fake.emit("tool_call", inside, ctx), undefined);
  assert.equal(confirms.length, 2, "inside the checkout needs no confirmation");
});

test("overview polling emits factory:overview and notifies only on new overdue tasks and errors", async () => {
  const calm = {
    ...overview,
    factories: overview.factories.map((f) => ({
      ...f,
      tasks: { ...f.tasks, overdue: 0, stages: f.tasks.stages.map((g) => ({ ...g, tasks: g.tasks.map((t) => ({ ...t, overdue: false })) })) },
    })),
  };
  const troubled = { ...overview, factories: [overview.factories[0], { ...overview.factories[1], error: "docs: no factory.yaml" }] };
  let polls = 0;
  const fake = fakePi((args) => (args[0] === "overview" ? (polls++ === 0 ? calm : troubled) : overview));
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 5 })(fake.pi as any);
  const { ctx, notes, autocomplete } = fakeCtx([]);

  await fake.emit("session_start", { reason: "startup" }, ctx);
  await fake.commands.get("factory").handler("watch", ctx);
  await new Promise((r) => setTimeout(r, 40));
  await fake.emit("session_shutdown", { reason: "quit" }, ctx);
  await new Promise((r) => setTimeout(r, 10));

  const polled = fake.emitted.filter((e) => e.channel === "factory:overview").map((e) => e.data as { deltas: any[] });
  assert.ok(polled.length >= 2, "initial poll plus at least one more");
  assert.deepEqual(polled[0].deltas, [], "the first poll has nothing to compare");
  assert.deepEqual(polled[1].deltas.map((d) => d.kind).sort(), ["factory_error", "task_overdue"]);
  const warnings = notes.filter((n) => n.level === "warning");
  assert.equal(warnings.length, 1, "notified once, for the change");
  assert.match(warnings[0].message, /gh\/12 overdue/);
  assert.match(warnings[0].message, /no factory\.yaml/);
  assert.equal(fake.sentMessages.length, 1, "wakes the agent once via non-blocking followUp");
  assert.equal(fake.sentMessages[0].message.customType, "factory:event");
  assert.deepEqual(fake.sentMessages[0].options, { triggerTurn: true, deliverAs: "followUp" });
  assert.match(fake.sentMessages[0].message.content, /OVERDUE: slop gh:12/);

  // Resuming a session that persisted watching=true keeps overview and autocomplete working.
  const resumed = fakeCtx(fake.entries);
  await fake.emit("session_start", { reason: "resume" }, resumed.ctx);
  await new Promise((r) => setTimeout(r, 15));
  await fake.emit("session_shutdown", { reason: "quit" }, resumed.ctx);
  assert.equal(autocomplete.length, 1, "autocomplete registers once per extension");
  const fallback = { getSuggestions: async () => null, applyCompletion: () => ({}) };
  const suggestions = await autocomplete[0](fallback).getSuggestions(["see #12"], 0, 7, {});
  assert.deepEqual(suggestions.items.map((i: any) => i.value), ["gh/12"]);
});

test("ctrl+alt+f opens the factory board", async () => {
  const fake = fakePi(() => overview);
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const shortcut = fake.shortcuts.get("ctrl+alt+f");
  assert.equal(shortcut?.description, "Open go-slop-factory board");
  const { ctx, notes } = fakeCtx([]);
  await shortcut.handler({ ...ctx, mode: "rpc" });
  assert.match(notes.at(-1)?.message ?? "", /needs the interactive TUI/);
});

test("factory_task_show, factory_task_reply, and restart action call the CLI and refresh", async () => {
  let running = true;
  const fake = fakePi((args) => {
    if (args[0] === "stop") {
      running = false;
      return "stopped";
    }
    if (args[0] === "status") return { surface: "local", deployed: true, running, active_runs: 0 };
    if (args[0] === "start") {
      running = true;
      return "started";
    }
    if (args[0] === "task" && args[1] === "show") {
      return { task: { id: "T-1", tracker: "local", title: "Add API", stage: "needs-answers" }, comments: [{ author: "bot", is_bot: true, body: "A or B?" }], runs: [], history: [] };
    }
    if (args[0] === "task" && args[1] === "reply") {
      return { tracker: "local", id: "T-1", comment: { id: "c2", body: "Use A" }, queued: false };
    }
    return overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx } = fakeCtx([]);

  const shown = await fake.tools.get("factory_task_show").execute("s1", { ref: "local:T-1" }, undefined, undefined, ctx);
  assert.equal(shown.details.task.stage, "needs-answers");
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["task", "show", "local:T-1"]);

  const replied = await fake.tools.get("factory_task_reply").execute("r1", { ref: "local:T-1", message: "Use A" }, undefined, undefined, ctx);
  assert.match(replied.content[0].text, /replied local\/T-1 \(applied\)/);
  assert.ok(fake.execCalls.some((c) => JSON.stringify(afterJson(c)) === JSON.stringify(["task", "reply", "local:T-1", "Use A"])));

  const resetReply = await fake.tools.get("factory_task_reply").execute("r2", { ref: "local:T-1", message: "Try again", resetLimits: true }, undefined, undefined, ctx);
  assert.match(resetReply.content[0].text, /replied local\/T-1 \(applied\)/);
  assert.ok(
    fake.execCalls.some((c) => JSON.stringify(afterJson(c)) === JSON.stringify(["task", "reply", "local:T-1", "Try again", "--reset-limits"])),
  );

  const restarted = await fake.tools.get("factory_lifecycle").execute("l1", { action: "restart" }, undefined, undefined, ctx);
  assert.equal(restarted.details.done, true);
  assert.ok(fake.execCalls.some((c) => JSON.stringify(afterJson(c)) === JSON.stringify(["stop"])));
  assert.ok(fake.execCalls.some((c) => JSON.stringify(afterJson(c)) === JSON.stringify(["start", "--background"])));
});

test("factory_task_followup and factory_task_exec forward flags and parse JSON results", async () => {
  const fake = fakePi((args) => {
    if (args[0] === "task" && args[1] === "followup") {
      return {
        run_id: "followup-1",
        tracker: "local",
        task_id: "T-1",
        environment: "app",
        agent: "dev",
        harness: "pi",
        executor: "sbx",
        container: "factory-sbx-task-app-T-1",
        resumed: true,
        state: "succeeded",
        exit_code: 0,
        stdout: "tests added",
        pushed: true,
      };
    }
    if (args[0] === "task" && args[1] === "exec") {
      return {
        run_id: "exec-1",
        tracker: "local",
        task_id: "T-1",
        environment: "app",
        executor: "sbx",
        container: "factory-sbx-task-app-T-1",
        work_dir: "/workspace/app",
        exit_code: 0,
        stdout: "ok",
        pushed: true,
      };
    }
    return overview;
  });
  createFactoryExtension({ resolveBinary: async () => "/bin/factory", pollMs: 60_000 })(fake.pi as any);
  const { ctx } = fakeCtx([]);

  const fu = await fake.tools
    .get("factory_task_followup")
    .execute("f1", { ref: "local:T-1", prompt: "Add tests", resume: false, push: true, outcome: "done" }, undefined, undefined, ctx);
  assert.match(fu.content[0].text, /followup local\/T-1 \(succeeded, resumed, pushed, factory-sbx-task-app-T-1\)/);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), [
    "task",
    "followup",
    "local:T-1",
    "--prompt",
    "Add tests",
    "--no-resume",
    "--push",
    "--outcome",
    "done",
  ]);

  const ex = await fake.tools
    .get("factory_task_exec")
    .execute("e1", { ref: "local:T-1", command: ["git", "status", "-s"], push: true }, undefined, undefined, ctx);
  assert.match(ex.content[0].text, /exec local\/T-1 exit=0 \(factory-sbx-task-app-T-1\) pushed/);
  assert.deepEqual(afterJson(fake.execCalls.at(-1)), ["task", "exec", "local:T-1", "--push", "--", "git", "status", "-s"]);
});
