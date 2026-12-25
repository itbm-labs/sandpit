// The periods and the groups of the Usage screen.

import type { api } from "../../lib/services.ts";
import { dayKey, dayStart, formatDay } from "../../lib/usage.ts";

/** Period is a part of the time that the user can select. */
export type Period = "today" | "week" | "month" | "all";

/** Periods are the periods, in the order of the screen. days is the number of days, with today, or 0 for all. */
export const Periods: ReadonlyArray<{ value: Period; label: string; days: number }> = [
  { value: "today", label: "Today", days: 1 },
  { value: "week", label: "Last 7 days", days: 7 },
  { value: "month", label: "Last 30 days", days: 30 },
  { value: "all", label: "All time", days: 0 },
];

/** ChartDays is the number of bars of the chart. */
export const ChartDays = 30;

/** daysOf returns the number of days of a period, or 0 for all time. */
export function daysOf(p: Period): number {
  return Periods.find((x) => x.value === p)?.days ?? 0;
}

/** sinceOf returns the start of a period for the daemon, or undefined for all time. */
export function sinceOf(p: Period, now: number): string | undefined {
  const days = daysOf(p);
  return days > 0 ? dayStart(now, days - 1).toISOString() : undefined;
}

/** inPeriod returns the days of a report that are in a period. */
export function inPeriod(items: readonly api.UsageItem[], p: Period, now: number): api.UsageItem[] {
  const days = daysOf(p);
  const first = days > 0 ? dayKey(now, days - 1) : "";
  return items.filter((i) => (i.day ?? "") >= first);
}

/** Group is what a line of the table stands for (api.UsageGroup). */
export type Group = "sandbox" | "agent" | "model" | "day";

export const Groups: ReadonlyArray<{ value: Group; label: string }> = [
  { value: "sandbox", label: "Sandbox" },
  { value: "agent", label: "Agent" },
  { value: "model", label: "Model" },
  { value: "day", label: "Day" },
];

/** itemName returns the name of a line. It is untrusted text. */
export function itemName(i: api.UsageItem, g: Group): string {
  switch (g) {
    case "sandbox":
      return i.sandbox || i.sandbox_id || "";
    case "agent":
      return i.agent ?? "";
    case "model":
      return i.model || "Not known";
    case "day":
      return formatDay(i.day ?? "");
  }
}

/** itemKey returns a key for a line that no other line has. */
export function itemKey(i: api.UsageItem): string {
  return [i.sandbox_id, i.sandbox, i.agent, i.provider, i.model, i.day].map((v) => v ?? "").join("\n");
}

/** chartTop returns the value at the top of the chart: 1, 2 or 5 with zeros, and not less than the largest value. */
export function chartTop(values: readonly number[]): number {
  const most = Math.max(1, ...values);
  const size = 10 ** Math.floor(Math.log10(most));
  return ([1, 2, 5].find((n) => n * size >= most) ?? 10) * size;
}
