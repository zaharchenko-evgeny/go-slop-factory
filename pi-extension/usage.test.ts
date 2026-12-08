import assert from "node:assert/strict";
import { test } from "node:test";

import type { Overview, OverviewFactory, TaskCard, TickResult } from "./types.ts";
import { extractFactoryCost, extractOverviewCost, extractTickUsage, formatCostUSD, formatUsageSummary, toPiUsage } from "./usage.ts";

const noCost = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };

function card(id: string, cost_usd?: number): TaskCard {
  return { tracker: "local", id, environment: "dev", title: id, stage: "build", labels: null, stage_age_minutes: 0, overdue: false, cost_usd };
}

function factory(costs: { factory?: number; tasks?: number; cards?: (number | undefined)[] }): OverviewFactory {
  return {
    name: "f",
    dir: "/f",
    surface: "local",
    status: { surface: "local", deployed: true, running: true, active_runs: 0 },
    tasks: {
      stages: [{ stage: "build", kind: "agent", tasks: (costs.cards ?? []).map((c, i) => card(`t${i}`, c)) }],
      total: costs.cards?.length ?? 0,
      overdue: 0,
      errors: null,
      cost_usd: costs.tasks,
    },
    cost_usd: costs.factory,
  };
}

function tick(extra: Partial<TickResult>): TickResult {
  return {
    event: { key: "k", kind: "run.finished" },
    facts: { task: { id: "1", tracker: "local", title: "t", stage: "build" } },
    traces: null,
    effects: null,
    applied: 0,
    dry_run: false,
    ...extra,
  };
}

test("toPiUsage returns undefined for absent or zero usage", () => {
  assert.equal(toPiUsage(undefined), undefined);
  assert.equal(toPiUsage(null), undefined);
  assert.equal(toPiUsage({}), undefined);
  assert.equal(toPiUsage({ tokens_in: 0, tokens_out: 0, cost_usd: 0 }), undefined);
  assert.equal(toPiUsage({ node: "build", usage: {} }), undefined);
});

test("toPiUsage maps RunFacts with only cost_usd", () => {
  assert.deepEqual(toPiUsage({ node: "build", cost_usd: 0.42 }), {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheWrite: 0,
    totalTokens: 0,
    cost: { ...noCost, total: 0.42 },
  });
});

test("toPiUsage prefers nested usage and falls back to top-level RunFacts counters", () => {
  const usage = toPiUsage({ tokens_in: 999, tokens_out: 50, cost_usd: 9, usage: { input_tokens: 1000, cache_tokens: 200, cost_usd: 0.04 } });
  assert.deepEqual(usage, {
    input: 1000,
    output: 50,
    cacheRead: 200,
    cacheWrite: 0,
    totalTokens: 1250,
    cost: { ...noCost, total: 0.04 },
  });
});

test("toPiUsage reads RunUsage with either token naming", () => {
  assert.deepEqual(toPiUsage({ input_tokens: 10, output_tokens: 5 })?.totalTokens, 15);
  assert.deepEqual(toPiUsage({ tokens_in: 7, tokens_out: 3 })?.totalTokens, 10);
});

test("toPiUsage ignores negative, NaN and infinite values", () => {
  assert.equal(toPiUsage({ input_tokens: -5, output_tokens: Number.NaN, cache_tokens: Number.POSITIVE_INFINITY, cost_usd: -1 }), undefined);
  const usage = toPiUsage({ tokens_in: -5, tokens_out: 20, cost_usd: Number.NaN, usage: { input_tokens: Number.NaN, tokens_in: 30 } });
  assert.deepEqual(usage, { input: 30, output: 20, cacheRead: 0, cacheWrite: 0, totalTokens: 50, cost: { ...noCost, total: 0 } });
});

test("extractTickUsage prefers tick usage over facts.run", () => {
  const facts = { task: { id: "1", tracker: "local", title: "t", stage: "build" }, run: { tokens_in: 1, cost_usd: 1 } };
  assert.equal(extractTickUsage(tick({ facts, usage: { input_tokens: 100, cost_usd: 0.5 } }))?.cost.total, 0.5);
  assert.equal(extractTickUsage(tick({ facts, usage: { input_tokens: 100, cost_usd: 0.5 } }))?.input, 100);
  assert.equal(extractTickUsage(tick({ facts }))?.cost.total, 1);
  assert.equal(extractTickUsage(tick({ facts, usage: {} }))?.cost.total, 1);
  assert.equal(extractTickUsage(tick({})), undefined);
  assert.equal(extractTickUsage(null), undefined);
  assert.equal(extractTickUsage(undefined), undefined);
});

test("extractFactoryCost prefers factory, then tasks, then the sum of task costs", () => {
  assert.equal(extractFactoryCost(factory({ factory: 3, tasks: 2, cards: [1] })), 3);
  assert.equal(extractFactoryCost(factory({ factory: 0, tasks: 2, cards: [1] })), 2);
  assert.equal(extractFactoryCost(factory({ cards: [0.25, undefined, -1, Number.NaN, 0.5] })), 0.75);
  assert.equal(extractFactoryCost(factory({ cards: [0, undefined] })), undefined);
  const nullStages = factory({});
  nullStages.tasks.stages = null;
  assert.equal(extractFactoryCost(nullStages), undefined);
});

test("extractOverviewCost sums factory costs", () => {
  const overview: Overview = { generated_at: "now", factories: [factory({ factory: 1 }), factory({ cards: [0.5] }), factory({})] };
  assert.equal(extractOverviewCost(overview), 1.5);
  assert.equal(extractOverviewCost({ generated_at: "now", factories: [factory({})] }), undefined);
  assert.equal(extractOverviewCost(undefined), undefined);
});

test("formatCostUSD shows four decimals under one cent and two otherwise", () => {
  assert.equal(formatCostUSD(0.0042), "$0.0042");
  assert.equal(formatCostUSD(0.01), "$0.01");
  assert.equal(formatCostUSD(1.234), "$1.23");
  assert.equal(formatCostUSD(0), undefined);
  assert.equal(formatCostUSD(-1), undefined);
  assert.equal(formatCostUSD(Number.NaN), undefined);
  assert.equal(formatCostUSD(undefined), undefined);
});

test("formatUsageSummary joins tokens and cost and drops zero parts", () => {
  assert.equal(formatUsageSummary(toPiUsage({ input_tokens: 1000, output_tokens: 200, cost_usd: 0.04 })), "1.2k tok · $0.04");
  assert.equal(formatUsageSummary(toPiUsage({ cost_usd: 0.04 })), "$0.04");
  assert.equal(formatUsageSummary(toPiUsage({ input_tokens: 1200 })), "1.2k tok");
  assert.equal(formatUsageSummary(toPiUsage({ input_tokens: 512 })), "512 tok");
  assert.equal(formatUsageSummary(toPiUsage({ input_tokens: 2_500_000 })), "2.5M tok");
  assert.equal(formatUsageSummary(undefined), undefined);
});
