// Maps the factory's run usage and cost counters onto Pi's `Usage` shape, and formats them for display.

import type { Overview, OverviewFactory, PiUsage, RunFacts, RunUsage, TickResult } from "./types.ts";

function positive(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : undefined;
}

function firstPositive(...values: unknown[]): number {
  for (const value of values) {
    const n = positive(value);
    if (n !== undefined) return n;
  }
  return 0;
}

/** Prefers the nested `usage` of a `RunFacts`, then its top-level counters. */
export function toPiUsage(raw: RunUsage | RunFacts | null | undefined): PiUsage | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const nested: RunUsage = "usage" in raw && raw.usage && typeof raw.usage === "object" ? raw.usage : {};
  const top = raw as RunUsage;
  const input = firstPositive(nested.input_tokens, nested.tokens_in, top.input_tokens, top.tokens_in);
  const output = firstPositive(nested.output_tokens, nested.tokens_out, top.output_tokens, top.tokens_out);
  const cacheRead = firstPositive(nested.cache_tokens, top.cache_tokens);
  const cacheWrite = 0;
  const total = firstPositive(nested.cost_usd, top.cost_usd);
  const totalTokens = input + output + cacheRead + cacheWrite;
  if (totalTokens === 0 && total === 0) return undefined;
  return { input, output, cacheRead, cacheWrite, totalTokens, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total } };
}

export function extractTickUsage(tick: TickResult | null | undefined): PiUsage | undefined {
  if (!tick) return undefined;
  return toPiUsage(tick.usage) ?? toPiUsage(tick.facts?.run);
}

export function extractFactoryCost(factory: OverviewFactory): number | undefined {
  const own = positive(factory.cost_usd);
  if (own !== undefined) return own;
  const tasks = positive(factory.tasks?.cost_usd);
  if (tasks !== undefined) return tasks;
  let sum = 0;
  for (const group of factory.tasks?.stages ?? []) {
    for (const task of group.tasks ?? []) sum += positive(task.cost_usd) ?? 0;
  }
  return sum > 0 ? sum : undefined;
}

export function extractOverviewCost(overview: Overview | undefined): number | undefined {
  let sum = 0;
  for (const factory of overview?.factories ?? []) sum += extractFactoryCost(factory) ?? 0;
  return sum > 0 ? sum : undefined;
}

export function formatCostUSD(usd: number | undefined): string | undefined {
  if (usd === undefined || !Number.isFinite(usd) || usd <= 0) return undefined;
  return `$${usd < 0.01 ? usd.toFixed(4) : usd.toFixed(2)}`;
}

function formatTokens(n: number): string {
  if (n < 1000) return String(Math.round(n));
  const [divisor, suffix] = n < 1_000_000 ? [1000, "k"] : [1_000_000, "M"];
  return `${(n / divisor).toFixed(1).replace(/\.0$/, "")}${suffix}`;
}

/** For example `1.2k tok · $0.04`; either part is dropped when it is zero. */
export function formatUsageSummary(usage: PiUsage | undefined): string | undefined {
  if (!usage) return undefined;
  const tokens = positive(usage.totalTokens);
  const parts = [tokens !== undefined ? `${formatTokens(tokens)} tok` : undefined, formatCostUSD(usage.cost?.total)].filter(
    (part): part is string => part !== undefined,
  );
  return parts.length > 0 ? parts.join(" · ") : undefined;
}
