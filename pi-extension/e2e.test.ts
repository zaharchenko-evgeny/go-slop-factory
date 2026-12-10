import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { formatStatusBar, formatWidgetLines } from "./board.ts";
import { FactoryClient } from "./client.ts";
import { formatDoctor } from "./commands.ts";
import type { ExecFn } from "./types.ts";

const execFileAsync = promisify(execFile);
const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");

function makeRealExec(env: NodeJS.ProcessEnv): ExecFn {
  return async (command, args, options) => {
    try {
      const { stdout, stderr } = await execFileAsync(command, args, {
        cwd: options?.cwd,
        timeout: options?.timeout,
        signal: options?.signal,
        env,
        maxBuffer: 10 * 1024 * 1024,
      });
      return { stdout, stderr, code: 0 };
    } catch (err: unknown) {
      const e = err as { stdout?: string; stderr?: string; code?: number | string; killed?: boolean };
      return {
        stdout: e.stdout ?? "",
        stderr: e.stderr ?? (err instanceof Error ? err.message : String(err)),
        code: typeof e.code === "number" ? e.code : 1,
        killed: e.killed,
      };
    }
  };
}

async function git(cwd: string, args: string[]): Promise<string> {
  const { stdout } = await execFileAsync("git", args, {
    cwd,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "e2e",
      GIT_AUTHOR_EMAIL: "e2e@example.com",
      GIT_COMMITTER_NAME: "e2e",
      GIT_COMMITTER_EMAIL: "e2e@example.com",
    },
  });
  return stdout.trim();
}

test("Pi FactoryClient works end-to-end against the real compiled Go factory binary", async () => {
  const scratch = mkdtempSync(join(tmpdir(), "factory-e2e-"));
  try {
    const binPath = join(scratch, "factory");
    await execFileAsync("go", ["build", "-o", binPath, "./cmd/factory"], {
      cwd: repoRoot,
      env: { ...process.env, CGO_ENABLED: "0" },
    });

    // Seed a bare git repository for local worktree checkout & push verification.
    const bareRepo = join(scratch, "origin.git");
    const seedDir = join(scratch, "seed");
    await git(scratch, ["init", "--bare", bareRepo]);
    await git(scratch, ["clone", bareRepo, seedDir]);
    await git(seedDir, ["checkout", "-b", "main"]);
    writeFileSync(join(seedDir, "README.md"), "# demo\n");
    await git(seedDir, ["add", "README.md"]);
    await git(seedDir, ["commit", "-m", "initial commit"]);
    await git(seedDir, ["push", "-u", "origin", "main"]);
    await git(bareRepo, ["symbolic-ref", "HEAD", "refs/heads/main"]);

    // Write a minimal factory definition with NO trackers: block (tests local SQLite DB fallback).
    const defDir = join(scratch, "my-factory");
    mkdirSync(join(defDir, "roles"), { recursive: true });
    writeFileSync(
      join(defDir, "factory.yaml"),
      `name: e2e-factory
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: pi
roles:
  dev:
    description: developer
    prompt: roles/dev.md
agents:
  dev:
    role: dev
    model: default
environments:
  main:
    repos:
      - { name: app, url: "${bareRepo}", branch: main, write: true }
surfaces:
  local:
    type: local
    executor: worktree
executors:
  worktree:
    type: worktree
`,
    );
    writeFileSync(
      join(defDir, "workflow.yaml"),
      `stages:
  final: [done]
  waiting:
    blocked:
      wait: 'task.last_human_comment_after_bot'
  working:
    in-dev:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: create-pr
    outcomes:
      done:
        do: [{ stage.set: done }]
      blocked:
        do: [{ stage.set: blocked }]
`,
    );
    writeFileSync(join(defDir, "roles", "dev.md"), "Implement the requested task.\n");

    const stateDir = join(scratch, "state");
    const exec = makeRealExec({ ...process.env, FACTORY_STATE: stateDir });
    const client = new FactoryClient({ bin: async () => binPath, exec, dir: defDir });

    // 1. Validate with doctor and confirm formatDoctor handles a clean factory.
    const doc = await client.doctor();
    assert.equal(doc.ok, true, JSON.stringify(doc));
    assert.equal(doc.factory, "e2e-factory");
    assert.deepEqual(doc.findings, []);
    assert.equal(formatDoctor(doc), "e2e-factory [local]: ok");

    const plugins = await client.plugins();
    assert.ok(Array.isArray(plugins.event_sources), JSON.stringify(plugins));

    // 2. Plan and apply deploy.
    const plan = await client.deploy({ plan: true });
    assert.equal(plan.surface, "local");
    assert.ok(plan.items.length > 0);
    await client.deploy({ plan: false });

    // 3. Submit multiple tasks (single + batch) into local SQLite DB.
    const single = await client.submitTasks([{ title: "Build CLI", body: "Add subcommands" }]);
    assert.equal(single.created.length, 1);
    assert.equal(single.created[0].tracker, "local");
    assert.equal(single.created[0].id, "T-1");

    const batch = await client.submitTasks([
      { title: "Write tests" },
      { title: "Add docs", labels: ["docs"] },
    ]);
    assert.equal(batch.created.length, 2);
    assert.deepEqual(
      batch.created.map((t) => t.id),
      ["T-2", "T-3"],
    );

    // A dry run previews T-1's next node and writes nothing.
    const preview = await client.runTask("T-1", { dryRun: true });
    assert.equal(preview?.dry_run, true, JSON.stringify(preview));
    assert.equal(preview?.facts.task.id, "T-1");
    assert.ok(preview?.effects?.some((e) => e.kind === "run.start" && e.args?.node === "implement"), JSON.stringify(preview));
    assert.equal((await client.showTask("T-1")).runs?.length ?? 0, 0);

    // 4. Overview & board formatters work against real Go JSON.
    const ov = await client.overview();
    assert.equal(ov.factories.length, 1);
    assert.equal(ov.factories[0].name, "e2e-factory");
    assert.equal(ov.factories[0].status.deployed, true);
    assert.equal(ov.factories[0].tasks.total, 3);
    assert.match(formatStatusBar(ov) ?? "", /factory 0\/1 running · 3 tasks/);
    assert.match(formatWidgetLines(ov).join("\n"), /e2e-factory \[local\] deployed · 3 tasks/);

    // 5. Open T-1 locally, make a commit, and hand back with push + outcome done.
    const opened = await client.openTask("T-1");
    assert.equal(opened.factory, "e2e-factory");
    assert.equal(opened.eligible_node, "implement");
    assert.ok(opened.work_dir.endsWith("/app"));
    assert.ok(opened.repo_dirs?.app === opened.work_dir);

    writeFileSync(join(opened.work_dir, "feature.txt"), "done\n");
    await git(opened.work_dir, ["add", "feature.txt"]);
    await git(opened.work_dir, ["commit", "-m", "implement T-1"]);

    const hb = await client.handbackTask("T-1", { push: true, outcome: "done", note: "done in pi" });
    assert.equal(hb.released, true);
    assert.equal(hb.pushed, true);
    assert.ok(hb.head_sha);

    const detail = await client.showTask("T-1");
    assert.equal(detail.task.stage, "done");

    // 6. Open T-2 locally, write uncommitted wip.txt, start the background daemon,
    // verify wip.txt survives daemon startup, stop the daemon, hand back, and reopen T-2.
    await client.attachTask("T-3", { stage: "blocked" }); // keep T-3 waiting so daemon does not spawn pi
    const opened2 = await client.openTask("T-2");
    const wipPath = join(opened2.work_dir, "wip.txt");
    writeFileSync(wipPath, "human work in progress\n");

    await client.start();
    const stRunning = await client.status();
    assert.equal(stRunning.running, true);
    assert.ok((stRunning.pid ?? 0) > 0);

    await new Promise((r) => setTimeout(r, 300));
    const { readFileSync } = await import("node:fs");
    assert.equal(readFileSync(wipPath, "utf8"), "human work in progress\n");
    const detailT2 = await client.showTask("T-2");
    assert.equal(detailT2.runs?.length ?? 0, 0, "daemon must not run automated nodes on leased T-2");

    // Reply to T-3 (offline sqlite tracker) and verify the human comment lands cleanly.
    const replied = await client.replyTask("T-3", "Proceed after T-2");
    assert.equal(replied.id, "T-3");
    const detailT3 = await client.showTask("T-3");
    assert.ok(detailT3.comments?.some((c) => c.body === "Proceed after T-2"), JSON.stringify(detailT3.comments));

    // Restart the daemon cleanly and confirm a new PID comes up.
    await client.restart();
    const stRestarted = await client.status();
    assert.equal(stRestarted.running, true);
    assert.ok((stRestarted.pid ?? 0) > 0);

    await client.stop();
    // Wait briefly for SIGTERM shutdown.
    let stopped = false;
    for (let i = 0; i < 40; i++) {
      const st = await client.status();
      if (!st.running) {
        stopped = true;
        break;
      }
      await new Promise((r) => setTimeout(r, 100));
    }
    assert.equal(stopped, true, "local daemon should stop after factory stop");

    const hb2 = await client.handbackTask("T-2");
    assert.equal(hb2.released, true);
    const reopened2 = await client.openTask("T-2");
    assert.notEqual(reopened2.lease_id, opened2.lease_id);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("triggerWebhook without url evaluates locally even with FACTORY_WEBHOOK_URL set", async () => {
  const scratch = mkdtempSync(join(tmpdir(), "factory-e2e-hook-"));
  try {
    const binPath = join(scratch, "factory");
    await execFileAsync("go", ["build", "-o", binPath, "./cmd/factory"], { cwd: repoRoot, env: { ...process.env, CGO_ENABLED: "0" } });
    const defDir = join(scratch, "hook-factory");
    mkdirSync(join(defDir, "roles"), { recursive: true });
    writeFileSync(
      join(defDir, "factory.yaml"),
      `name: hook-e2e
defaults: { harness: shell }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev }
environments:
  main: {}
webhooks:
  ci: {}
`,
    );
    writeFileSync(
      join(defDir, "workflow.yaml"),
      `stages:
  final: [done]
nodes:
  ship:
    agent: dev
    webhook: ci
    output: read-only
    outcomes:
      done: { do: [] }
`,
    );
    writeFileSync(join(defDir, "roles", "dev.md"), "Ship it.\n");
    // A dead receiver: contacting it would fail the call.
    const exec = makeRealExec({ ...process.env, FACTORY_STATE: join(scratch, "state"), FACTORY_WEBHOOK_URL: "http://127.0.0.1:1" });
    const client = new FactoryClient({ bin: async () => binPath, exec, dir: defDir });

    const fired = await client.triggerWebhook("ci", { payload: { sha: "abc" }, dryRun: true });
    assert.equal(fired.mode, "local", JSON.stringify(fired));
    if (fired.mode !== "local") return;
    assert.equal(fired.webhook, "ci");
    assert.equal(fired.tick?.dry_run, true);
    assert.ok(fired.tick?.effects?.some((e) => e.kind === "run.start" && e.args?.node === "ship"), JSON.stringify(fired));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
