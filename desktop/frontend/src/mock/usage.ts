// The mock of UsageService: requests of the last 45 days, and the report and
// the budgets that the daemon makes from them.

import type { api } from "../lib/services.ts";
import { formatTokens } from "../lib/usage.ts";
import { probes } from "./probes.ts";
import { MockError } from "./runtime.ts";

const Day = 24 * 60 * 60 * 1000;

/** UsageRow are the requests of one sandbox to one model on one day. */
export interface UsageRow {
  /** at is a time of the day. */
  at: number;
  sandboxID: string;
  sandbox: string;
  agent: string;
  provider: string;
  model: string;
  requests: number;
  incomplete: number;
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  subscription: boolean;
}

/** prices are the prices of the user in US dollars for one million tokens. */
const prices: Record<string, { input: number; output: number; cacheRead: number; cacheWrite: number }> = {
  "example-code": { input: 1.25, output: 10, cacheRead: 0.125, cacheWrite: 1.25 },
};

/** demoUsageRows returns the requests of the demo sandboxes, and of one that does not exist now. */
export function demoUsageRows(now: number): UsageRow[] {
  const rows: UsageRow[] = [];
  const add = (days: number, size: number, r: Pick<UsageRow, "sandboxID" | "sandbox" | "agent" | "provider" | "model" | "subscription">) => {
    rows.push({
      ...r,
      at: now - days * Day,
      requests: Math.round(42 * size),
      incomplete: 0,
      input: Math.round(9_400 * size),
      output: Math.round(18_200 * size),
      cacheRead: Math.round(2_650_000 * size),
      cacheWrite: r.provider === "anthropic" ? Math.round(214_000 * size) : 0,
    });
  };
  for (let d = 0; d < 45; d++) {
    // Less work on two days of each week.
    const week = [1, 0.7, 1.4, 1.15, 0.85, 0.12, 0][(d + 1) % 7];
    const wave = 0.75 + 0.35 * Math.sin(d * 1.7);
    if (week === 0) {
      continue;
    }
    if (d < 24) {
      add(d, week * wave, { sandboxID: "sb-7f3a9c", sandbox: "claude-sandpit", agent: "claude", provider: "anthropic", model: "example-large", subscription: true });
      if (d % 3 === 0) {
        add(d, week * 0.2, { sandboxID: "sb-7f3a9c", sandbox: "claude-sandpit", agent: "claude", provider: "anthropic", model: "example-small", subscription: true });
      }
    } else {
      add(d, week * wave * 0.8, { sandboxID: "sb-31ce07", sandbox: "claude-api", agent: "claude", provider: "anthropic", model: "example-large", subscription: true });
    }
    if (d < 12) {
      add(d, week * wave * 0.55, { sandboxID: "sb-2b81d0", sandbox: "codex-webapp", agent: "codex", provider: "openai", model: "example-code", subscription: false });
    }
    if (d > 3 && d < 30 && d % 4 === 0) {
      add(d, week * 0.3, { sandboxID: "sb-c4e512", sandbox: "gemini-docs", agent: "gemini", provider: "google", model: "example-fast", subscription: false });
    }
  }
  // The attempts of the task fix-login (tasks.ts).
  add(0, 0.11, { sandboxID: "sb-task01", sandbox: "fix-login-1", agent: "claude", provider: "anthropic", model: "example-large", subscription: true });
  add(0, 0.06, { sandboxID: "sb-task02", sandbox: "fix-login-2", agent: "codex", provider: "openai", model: "example-code", subscription: false });
  add(0, 0.34, { sandboxID: "sb-task03", sandbox: "fix-login-3", agent: "claude", provider: "anthropic", model: "example-large", subscription: true });
  return rows;
}

/** xssUsageRows returns requests with the probes in the names. */
export function xssUsageRows(now: number): UsageRow[] {
  return demoUsageRows(now).map((r, i) => ({ ...r, sandbox: i % 2 ? probes.img : probes.bidi, agent: probes.iframe, model: probes.script, provider: probes.svg }));
}

/** dayOf returns the day of a time, for example 2026-01-31. The mock daemon has the time zone of the browser. */
export function dayOf(t: number): string {
  const d = new Date(t);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

function itemOf(rows: readonly UsageRow[]): api.UsageItem {
  const t = { input: 0, output: 0, cache_read: 0, cache_write: 0, reasoning: 0, total: 0 };
  const out: api.UsageItem = { requests: 0, incomplete_requests: 0, tokens: t, subscription_tokens: 0 };
  const unpriced = new Set<string>();
  for (const r of rows) {
    const total = r.input + r.output + r.cacheRead + r.cacheWrite;
    out.requests += r.requests;
    out.incomplete_requests += r.incomplete;
    t.input += r.input;
    t.output += r.output;
    t.cache_read += r.cacheRead;
    t.cache_write += r.cacheWrite;
    t.total += total;
    const p = Object.hasOwn(prices, r.model) ? prices[r.model] : undefined;
    if (r.subscription) {
      out.subscription_tokens += total;
    } else if (p) {
      out.cost_usd = (out.cost_usd ?? 0) + (r.input * p.input + r.output * p.output + r.cacheRead * p.cacheRead + r.cacheWrite * p.cacheWrite) / 1e6;
    } else {
      unpriced.add(r.model);
    }
  }
  if (unpriced.size > 0) {
    out.unpriced_models = [...unpriced].sort();
  }
  return out;
}

/** UsageHost is the part of the mock that the usage needs. */
export interface UsageHost {
  state: () => { usageRows: UsageRow[]; budgets: Record<string, api.Budget>; sandboxes: api.Sandbox[] };
  needDaemon: () => void;
  findSandbox: (key: string) => api.Sandbox;
}

/** usageService returns the methods of UsageService. */
export function usageService(h: UsageHost): Record<string, (...args: never[]) => unknown> {
  const report = (p: api.GetUsageParams) => {
    h.needDaemon();
    const by = String(p.by || "sandbox");
    const since = p.since ? Date.parse(p.since) : 0;
    const rows = h.state().usageRows.filter((r) => r.at >= since && (!p.sandbox || r.sandboxID === p.sandbox || r.sandbox === p.sandbox));
    const groups = new Map<string, UsageRow[]>();
    for (const r of rows) {
      const key = by === "day" ? dayOf(r.at) : by === "agent" ? r.agent : by === "model" ? `${r.provider}/${r.model}` : r.sandboxID;
      groups.set(key, [...(groups.get(key) ?? []), r]);
    }
    const items = [...groups].map(([key, list]): api.UsageItem => {
      const r = list[0];
      const names: Partial<api.UsageItem> =
        by === "day"
          ? { day: key }
          : by === "agent"
            ? { agent: r.agent }
            : by === "model"
              ? { provider: r.provider, model: r.model }
              : { sandbox: r.sandbox, sandbox_id: r.sandboxID, agent: r.agent, removed: !h.state().sandboxes.some((s) => s.id === r.sandboxID) };
      return { ...itemOf(list), ...names };
    });
    items.sort((a, b) => (by === "day" ? (a.day ?? "").localeCompare(b.day ?? "") : b.tokens.total - a.tokens.total));
    const total = itemOf(rows);
    const notes: string[] = [];
    if (typeof total.cost_usd === "number") {
      notes.push("The costs are estimates, not an invoice.");
    }
    if (total.unpriced_models?.length) {
      notes.push(`Sandpit has no price for ${total.unpriced_models.join(", ")}. To see a cost, add the prices to usage.prices in settings.yaml.`);
    }
    if (total.subscription_tokens > 0) {
      notes.push(`A subscription paid for ${formatTokens(total.subscription_tokens)} tokens. They have no price of their own.`);
    }
    return { report: { by, since: p.since, items, total, unread: [] }, notes };
  };
  const budgetOf = (sandbox: string): api.BudgetStatus => {
    h.needDaemon();
    const sb = h.findSandbox(sandbox);
    const own = h.state().budgets[sb.id];
    const budget = { period: "total", action: "alert", ...own } as api.Budget;
    const start = new Date();
    start.setHours(0, 0, 0, 0);
    const since = budget.period === ("day" as api.BudgetPeriod) ? start.getTime() : budget.period === ("month" as api.BudgetPeriod) ? start.setDate(1) : 0;
    const used = itemOf(h.state().usageRows.filter((r) => r.sandboxID === sb.id && r.at >= since));
    const cost = used.cost_usd ?? 0;
    const exceeded = Boolean((budget.tokens && used.tokens.total >= budget.tokens) || (budget.cost_usd && cost >= budget.cost_usd));
    return {
      budget,
      source: (own ? "sandbox" : "settings") as api.BudgetStatusSource,
      limited: Boolean(budget.tokens || budget.cost_usd),
      used_tokens: used.tokens.total,
      used_cost_usd: cost,
      exceeded,
      blocked: exceeded && budget.action === "block",
      unpriced_models: budget.cost_usd ? (used.unpriced_models ?? []) : [],
      since: since ? new Date(since).toISOString() : undefined,
    };
  };
  return {
    Report: report,
    Budget: budgetOf,
    SetBudget: (sandbox: string, b: api.Budget) => {
      h.needDaemon();
      if ((b.tokens ?? 0) < 0 || (b.cost_usd ?? 0) < 0) {
        throw new MockError("invalid_argument", "the budget is not valid");
      }
      h.state().budgets[h.findSandbox(sandbox).id] = b;
      return budgetOf(sandbox);
    },
    ResetBudget: (sandbox: string) => {
      h.needDaemon();
      delete h.state().budgets[h.findSandbox(sandbox).id];
      return budgetOf(sandbox);
    },
  };
}
