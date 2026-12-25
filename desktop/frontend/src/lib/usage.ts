// Rules for the tokens, the estimated cost and the budgets of the agents:
// the Usage screen and the Overview tab of a sandbox use them. The texts are
// the same as in the CLI (internal/usage), in the form of a screen.

import { formatTime } from "./format.ts";
import type { api } from "./services.ts";

/** MaxTokens and MaxCost are the largest limits of a budget (config.MaxTokenCount and MaxBudgetCost). */
export const MaxTokens = 1_000_000_000_000_000;
export const MaxCost = 1_000_000_000;

/** formatTokens writes a number of tokens in a short form, for example "950", "12.3k" or "4.6M". */
export function formatTokens(n: number | null | undefined): string {
  if (typeof n !== "number" || !Number.isFinite(n) || n < 0) {
    return "0";
  }
  let v = n;
  let unit = "";
  for (const u of ["k", "M", "G", "T"]) {
    if (v < 999.95) {
      break;
    }
    v /= 1000;
    unit = u;
  }
  return unit === "" ? String(Math.round(n)) : v.toFixed(1).replace(/\.0$/, "") + unit;
}

/** formatDollars writes an estimated cost in US dollars. */
export function formatDollars(cost: number): string {
  if (cost > 0 && cost < 0.005) {
    return "less than $0.01";
  }
  return "$" + cost.toLocaleString("en-GB", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
}

/** CostPart are the values of an item that decide the text of its cost. */
export type CostPart = Pick<api.UsageItem, "cost_usd" | "unpriced_models" | "subscription_tokens">;

/**
 * costText returns the text of the estimated cost. A model with no price
 * adds "+ ?" to the cost of the others.
 */
export function costText(i: CostPart): string {
  const unpriced = (i.unpriced_models ?? []).length > 0;
  if (typeof i.cost_usd === "number") {
    return formatDollars(i.cost_usd) + (unpriced ? " + ?" : "");
  }
  if (unpriced) {
    return "No price";
  }
  return i.subscription_tokens > 0 ? "Subscription" : "-";
}

/** Total is the sum of several items. */
export interface Total extends CostPart {
  tokens: number;
  requests: number;
}

/** sumItems adds the items of a report. */
export function sumItems(items: readonly api.UsageItem[]): Total {
  let tokens = 0;
  let requests = 0;
  let subscription = 0;
  let cost: number | undefined;
  const unpriced = new Set<string>();
  for (const i of items) {
    tokens += i.tokens.total;
    requests += i.requests;
    subscription += i.subscription_tokens;
    if (typeof i.cost_usd === "number") {
      cost = (cost ?? 0) + i.cost_usd;
    }
    for (const m of i.unpriced_models ?? []) {
      unpriced.add(m);
    }
  }
  return { tokens, requests, subscription_tokens: subscription, cost_usd: cost, unpriced_models: [...unpriced] };
}

/** dayStart returns the start of the day that was back days before now. */
export function dayStart(now: number, back = 0): Date {
  const d = new Date(now);
  d.setHours(0, 0, 0, 0);
  d.setDate(d.getDate() - back);
  return d;
}

/** dayKey returns a day as the report writes it, for example "2026-01-31". back is the number of days before now. */
export function dayKey(now: number, back = 0): string {
  const d = dayStart(now, back);
  const two = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;
}

/** Day is the usage of one day of the chart. */
export interface Day {
  day: string;
  item: api.UsageItem | null;
}

/** lastDays returns the last n days, the oldest first. A day with no requests has no item. */
export function lastDays(items: readonly api.UsageItem[], now: number, n: number): Day[] {
  const byDay = new Map(items.map((i) => [i.day ?? "", i]));
  return Array.from({ length: n }, (_, i) => {
    const day = dayKey(now, n - 1 - i);
    return { day, item: byDay.get(day) ?? null };
  });
}

/** formatDay writes a day of a report, for example "25 Dec 2026". Another text comes back with no change. */
export function formatDay(day: string, year = true): string {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  if (!m) {
    return day;
  }
  return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).toLocaleDateString("en-GB", { day: "numeric", month: "short", year: year ? "numeric" : undefined });
}

const tokenUnits: Readonly<Record<string, number>> = { "": 1, k: 1e3, m: 1e6, g: 1e9 };

/** parseTokens reads "20000", "500k", "1.5M" or "2G" as the CLI does. It returns null for another text. */
export function parseTokens(text: string): number | null {
  const m = /^(\d+(?:\.\d+)?)([kmg]?)$/i.exec(text.trim());
  if (!m) {
    return null;
  }
  // A product such as 1.1 * 1e6 is not exact: the nearest number decides.
  const v = Number(m[1]) * tokenUnits[m[2].toLowerCase()];
  const whole = Math.round(v);
  return Math.abs(v - whole) < 1e-3 && whole <= MaxTokens ? whole : null;
}

/** tokensInput writes a limit for the field of the dialog, so that parseTokens gives the same number. */
export function tokensInput(n: number): string {
  for (const unit of ["g", "m", "k"]) {
    const size = tokenUnits[unit];
    if (n >= size && n % (size / 10) === 0) {
      return `${n / size}${unit === "k" ? "k" : unit.toUpperCase()}`;
    }
  }
  return String(n);
}

/** periodNames are the periods of a budget. */
export const periodNames: Readonly<Record<string, string>> = { day: "Each day", month: "Each month", total: "In total" };

/** Limit is one limit of a budget with its use. */
export interface Limit {
  /** percent is the used part. It can be more than 100. */
  percent: number;
  text: string;
}

/** budgetLimits returns the limits of a budget: tokens, cost, or both. */
export function budgetLimits(st: api.BudgetStatus): Limit[] {
  const out: Limit[] = [];
  const { tokens, cost_usd: cost } = st.budget;
  if (tokens) {
    out.push({ percent: (st.used_tokens / tokens) * 100, text: `${formatTokens(st.used_tokens)} of ${formatTokens(tokens)} tokens` });
  }
  if (cost) {
    out.push({ percent: (st.used_cost_usd / cost) * 100, text: `${formatDollars(st.used_cost_usd)} of ${formatDollars(cost)}` });
  }
  return out;
}

/** budgetState returns the badge of a budget. */
export function budgetState(st: api.BudgetStatus): { text: string; tone: string } {
  if (st.blocked) {
    return { text: "Blocked", tone: "bad" };
  }
  if (st.exceeded) {
    return { text: "Used up", tone: "warn" };
  }
  return budgetLimits(st).some((l) => l.percent >= 80) ? { text: "More than 80 % used", tone: "warn" } : { text: "OK", tone: "ok" };
}

/** budgetAgain tells when the budget starts again, or "". */
export function budgetAgain(st: api.BudgetStatus): string {
  const at = formatTime(st.until);
  return at ? `The budget starts again at ${at}.` : "";
}
