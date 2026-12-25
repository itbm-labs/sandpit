import { describe, expect, it } from "vitest";
import type { api } from "./services.ts";
import { budgetLimits, budgetState, costText, dayKey, formatDay, formatDollars, formatTokens, lastDays, parseTokens, sumItems, tokensInput } from "./usage.ts";

function item(over: Partial<api.UsageItem> & { total?: number }): api.UsageItem {
  const { total = 0, ...rest } = over;
  return { requests: 1, incomplete_requests: 0, subscription_tokens: 0, tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0, reasoning: 0, total }, ...rest };
}

function status(b: api.Budget, over: Partial<api.BudgetStatus> = {}): api.BudgetStatus {
  return { budget: b, blocked: false, exceeded: false, limited: true, source: "sandbox" as api.BudgetStatusSource, unpriced_models: [], used_cost_usd: 0, used_tokens: 0, ...over };
}

describe("tokens", () => {
  it("writes numbers as the CLI does", () => {
    expect([0, 950, 999, 1000, 12_345, 999_949, 999_950, 4_600_000, 15_400_000_000].map(formatTokens)).toEqual(["0", "950", "999", "1k", "12.3k", "999.9k", "1M", "4.6M", "15.4G"]);
    expect([null, undefined, -1, Number.NaN].map(formatTokens)).toEqual(["0", "0", "0", "0"]);
  });

  it("reads the numbers of a budget", () => {
    expect(["20000", "500k", " 1.5M ", "2g", "1.1M"].map(parseTokens)).toEqual([20_000, 500_000, 1_500_000, 2_000_000_000, 1_100_000]);
    expect(["", "k", "-5", "1e9", "1.5", "0.0001k", "20 M", "99999999G", "5T"].map(parseTokens)).toEqual(Array(9).fill(null));
    for (const n of [1, 999, 1500, 20_000, 1_100_000, 1_234_567, 50_000_000, 2_500_000_000]) {
      expect(parseTokens(tokensInput(n))).toBe(n);
    }
    expect(tokensInput(20_000_000)).toBe("20M");
  });
});

describe("cost", () => {
  it("tells a missing price and a subscription", () => {
    expect(formatDollars(1234.5)).toBe("$1,234.50");
    expect(formatDollars(0.001)).toBe("less than $0.01");
    expect(costText(item({ cost_usd: 1.234 }))).toBe("$1.23");
    expect(costText(item({ cost_usd: 1.234, unpriced_models: ["m"] }))).toBe("$1.23 + ?");
    expect(costText(item({ unpriced_models: ["m"], subscription_tokens: 5 }))).toBe("No price");
    expect(costText(item({ subscription_tokens: 5 }))).toBe("Subscription");
    expect(costText(item({}))).toBe("-");
  });

  it("adds the items, and a cost only where there is one", () => {
    const sum = sumItems([item({ total: 5, cost_usd: 1, unpriced_models: ["a"] }), item({ total: 7, subscription_tokens: 7 }), item({ total: 1, unpriced_models: ["a", "b"] })]);
    expect(sum).toEqual({ tokens: 13, requests: 3, subscription_tokens: 7, cost_usd: 1, unpriced_models: ["a", "b"] });
    expect(sumItems([item({ total: 1 })]).cost_usd).toBeUndefined();
  });
});

describe("days", () => {
  it("has a day for each bar, also with no requests", () => {
    const now = new Date(2026, 2, 2, 0, 30).getTime();
    const days = lastDays([item({ day: "2026-02-28", total: 9 })], now, 4);
    expect(days.map((d) => d.day)).toEqual(["2026-02-27", "2026-02-28", "2026-03-01", "2026-03-02"]);
    expect(days.map((d) => d.item?.tokens.total ?? 0)).toEqual([0, 9, 0, 0]);
    expect(dayKey(now)).toBe("2026-03-02");
    expect(formatDay("2026-02-28")).toBe("28 Feb 2026");
    expect(formatDay("soon")).toBe("soon");
  });
});

describe("budgets", () => {
  it("shows the used part and the state", () => {
    const b = status({ tokens: 1000, cost_usd: 5 }, { used_tokens: 850, used_cost_usd: 1 });
    expect(budgetLimits(b)).toEqual([
      { percent: 85, text: "850 of 1k tokens" },
      { percent: 20, text: "$1.00 of $5.00" },
    ]);
    expect(budgetState(b).text).toBe("More than 80 % used");
    expect(budgetState(status({ tokens: 1000 })).text).toBe("OK");
    expect(budgetState(status({ tokens: 1 }, { exceeded: true })).text).toBe("Used up");
    expect(budgetState(status({ tokens: 1 }, { exceeded: true, blocked: true })).text).toBe("Blocked");
    expect(budgetLimits(status({}))).toEqual([]);
  });
});
