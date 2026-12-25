// Rules of the Overview tab that do not need React: the time of the charts,
// the points and the paths of the lines, the network traffic from the log,
// and the hosts that Sandpit denied. The records come from the daemon and
// name hosts that a guest chose: they are data, never HTML.

import type { api, UsagePoint } from "../../lib/services.ts";
import { isMcpCall, ruleProblem, ruleTarget } from "./model.ts";

/** ChartTime is the longest time of the charts: the app keeps the samples of 30 minutes (services/usage.go). */
export const ChartTime = 30 * 60 * 1000;

/** MinChartTime is the shortest time of the charts. A sandbox that started now has a line that grows from the right. */
export const MinChartTime = 5 * 60 * 1000;

/** TrafficBars is the number of bars of the network chart. */
export const TrafficBars = 30;

/** TrafficLimit is the most records that the network chart reads. */
export const TrafficLimit = 5000;

/** DeniedLimit is the number of denied connections that the tab reads. */
export const DeniedLimit = 200;

/** MaxDenied is the most denied hosts that the tab shows. */
export const MaxDenied = 8;

// MaxGap is the longest time between two samples that a line joins. The app
// takes a sample each 15 seconds or more often, but none while the daemon
// does not answer or while the computer sleeps.
const MaxGap = 60 * 1000;

/** Span is the time of the charts, in milliseconds since 1970. */
export interface Span {
  from: number;
  to: number;
}

/** Point is a value at a time. */
export interface Point {
  t: number;
  v: number;
}

/** chartSpan returns the time of the charts: from the first sample to now, in its limits. */
export function chartSpan(points: readonly UsagePoint[], now: number): Span {
  const first = points.find((p) => Number.isFinite(p.time))?.time ?? now;
  return { from: Math.max(now - ChartTime, Math.min(first, now - MinChartTime)), to: now };
}

/** usagePoints returns the values of one measure that are in the time of the chart. */
export function usagePoints(points: readonly UsagePoint[], key: "cpu_percent" | "memory_bytes" | "disk_bytes", span: Span): Point[] {
  const out: Point[] = [];
  for (const p of points) {
    const v = p[key];
    if (typeof v === "number" && Number.isFinite(v) && v >= 0 && p.time >= span.from && p.time <= span.to) {
      out.push({ t: p.time, v });
    }
  }
  return out;
}

/** Traffic is the number of bytes in a part of the time. */
export interface Traffic {
  sent: number;
  received: number;
}

function count(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v) && v > 0 ? v : 0;
}

/**
 * trafficBars adds the bytes of the connections to equal parts of the time.
 * The log has a connection when it ends, so its bytes are in one bar.
 */
export function trafficBars(records: readonly api.NetworkRecord[], span: Span, n = TrafficBars): Traffic[] {
  const bars = Array.from({ length: n }, (): Traffic => ({ sent: 0, received: 0 }));
  const step = (span.to - span.from) / n;
  for (const r of records) {
    const t = Date.parse(r.time);
    if (!(t >= span.from && t <= span.to) || !(step > 0)) {
      continue;
    }
    const bar = bars[Math.min(n - 1, Math.floor((t - span.from) / step))];
    bar.sent += count(r.bytes_sent);
    bar.received += count(r.bytes_received);
  }
  return bars;
}

/** barSpan returns the time of one bar. */
export function barSpan(span: Span, i: number, n = TrafficBars): Span {
  const step = (span.to - span.from) / n;
  return { from: span.from + i * step, to: span.from + (i + 1) * step };
}

/** totalTraffic returns the sum of the bars. */
export function totalTraffic(bars: readonly Traffic[]): Traffic {
  return bars.reduce((a, b) => ({ sent: a.sent + b.sent, received: a.received + b.received }), { sent: 0, received: 0 });
}

const round = (n: number) => Math.round(n * 100) / 100;

/**
 * linePaths returns the paths of a line and of the area under it, for a
 * picture of 100 by 100 units. A long time with no sample is a gap.
 */
export function linePaths(points: readonly Point[], span: Span, max: number): { line: string; area: string } {
  const width = span.to - span.from;
  if (!(width > 0) || !(max > 0)) {
    return { line: "", area: "" };
  }
  const x = (p: Point) => round(((p.t - span.from) / width) * 100);
  const y = (p: Point) => round(100 - Math.min(1, p.v / max) * 100);
  let line = "";
  let area = "";
  let start = 0;
  points.forEach((p, i) => {
    const last = i === points.length - 1 || points[i + 1].t - p.t > MaxGap;
    line += `${i === start ? "M" : "L"}${x(p)} ${y(p)}`;
    area += i === start ? `M${x(p)} 100L${x(p)} ${y(p)}` : `L${x(p)} ${y(p)}`;
    if (last) {
      area += `L${x(p)} 100Z`;
      start = i + 1;
    }
  });
  return { line, area };
}

/** nearest returns the index of the point that is nearest to a time, or -1. */
export function nearest(points: readonly Point[], t: number): number {
  let best = -1;
  points.forEach((p, i) => {
    if (best < 0 || Math.abs(p.t - t) < Math.abs(points[best].t - t)) {
      best = i;
    }
  });
  return best;
}

/** niceMax returns the top of a chart with no limit: a little over the largest value. */
export function niceMax(values: readonly number[], least = 1): number {
  return Math.max(least, ...values) * 1.1;
}

/** DeniedHost is a host that Sandpit denied one or more times. */
export interface DeniedHost {
  /** target is the host with the port. */
  target: string;
  /** count is the number of the connections in the last records. */
  count: number;
  /** last is the newest record. */
  last: api.NetworkRecord;
}

/**
 * deniedHosts returns the hosts of the denied connections, the newest
 * first. It leaves out the calls of MCP servers and the lookups of names,
 * because a network rule does not change them. A summary record counts as
 * all the records that it stands for.
 */
export function deniedHosts(records: readonly api.NetworkRecord[], max = MaxDenied): DeniedHost[] {
  const hosts = new Map<string, DeniedHost>();
  for (const r of records) {
    const target = ruleTarget(r).toLowerCase();
    if (r.decision !== "deny" || target === "" || isMcpCall(r) || ruleProblem(r) !== "") {
      continue;
    }
    const old = hosts.get(target);
    if (!old) {
      hosts.set(target, { target, count: count(r.count) || 1, last: r });
      continue;
    }
    old.count += count(r.count) || 1;
    if (Date.parse(r.time) > Date.parse(old.last.time)) {
      old.last = r;
    }
  }
  return [...hosts.values()].sort((a, b) => Date.parse(b.last.time) - Date.parse(a.last.time)).slice(0, max);
}
