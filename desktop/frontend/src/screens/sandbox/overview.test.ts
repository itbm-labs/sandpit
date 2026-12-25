// The rules of the Overview tab: the time of the charts, the lines, the
// traffic and the denied hosts.

import { describe, expect, it } from "vitest";
import type { api, UsagePoint } from "../../lib/services.ts";
import { chartSpan, ChartTime, deniedHosts, linePaths, MinChartTime, nearest, niceMax, totalTraffic, trafficBars, usagePoints } from "./overview.ts";

const now = Date.parse("2026-12-01T10:00:00Z");
const minute = 60_000;

function record(over: Record<string, unknown>): api.NetworkRecord {
  return { time: new Date(now - minute).toISOString(), sandbox: "s", host: "a.example.com", port: 443, decision: "deny", path_type: "transparent", rule_id: "", ...over } as unknown as api.NetworkRecord;
}

describe("chartSpan", () => {
  it("starts at the first sample, in its limits", () => {
    const at = (m: number): UsagePoint[] => [{ time: now - m * minute }, { time: now }];
    expect(chartSpan(at(12), now)).toEqual({ from: now - 12 * minute, to: now });
    expect(chartSpan(at(1), now).from).toBe(now - MinChartTime);
    expect(chartSpan(at(90), now).from).toBe(now - ChartTime);
    expect(chartSpan([], now).from).toBe(now - MinChartTime);
  });
});

describe("usagePoints", () => {
  it("leaves out the values that the daemon did not measure", () => {
    const points = [
      { time: now - 9 * minute, cpu_percent: 5 },
      { time: now - 3000, cpu_percent: null },
      { time: now - 2000, cpu_percent: 12, memory_bytes: 7 },
      { time: now - 1000, cpu_percent: Number.NaN },
      { time: now, cpu_percent: 0 },
    ] as unknown as UsagePoint[];
    const span = { from: now - 5 * minute, to: now };
    expect(usagePoints(points, "cpu_percent", span)).toEqual([
      { t: now - 2000, v: 12 },
      { t: now, v: 0 },
    ]);
    expect(usagePoints(points, "memory_bytes", span)).toEqual([{ t: now - 2000, v: 7 }]);
    expect(usagePoints(points, "disk_bytes", span)).toEqual([]);
  });
});

describe("linePaths", () => {
  const span = { from: 0, to: 100_000 };

  it("draws a line and the area under it", () => {
    const { line, area } = linePaths(
      [
        { t: 0, v: 0 },
        { t: 50_000, v: 5 },
        { t: 100_000, v: 20 },
      ],
      span,
      10,
    );
    // The last value is over the top of the chart.
    expect(line).toBe("M0 100L50 50L100 0");
    expect(area).toBe("M0 100L0 100L50 50L100 0L100 100Z");
  });

  it("has a gap when the app took no samples", () => {
    const { line, area } = linePaths(
      [
        { t: 0, v: 10 },
        { t: 5000, v: 10 },
        { t: 90_000, v: 10 },
        { t: 95_000, v: 10 },
      ],
      span,
      10,
    );
    expect(line).toBe("M0 0L5 0M90 0L95 0");
    expect(area.match(/Z/g)?.length).toBe(2);
  });

  it("draws nothing with no time or no top", () => {
    expect(linePaths([{ t: 0, v: 1 }], { from: 5, to: 5 }, 10).line).toBe("");
    expect(linePaths([{ t: 0, v: 1 }], span, 0).line).toBe("");
    expect(linePaths([], span, 1)).toEqual({ line: "", area: "" });
  });
});

describe("trafficBars", () => {
  const span = { from: now - 10 * minute, to: now };

  it("adds the bytes of the connections of each part", () => {
    const at = (m: number, sent: unknown, received: unknown) => record({ time: new Date(now - m * minute).toISOString(), bytes_sent: sent, bytes_received: received });
    const bars = trafficBars([at(10, 1, 2), at(9.5, 10, 20), at(0, 5, 6), at(11, 1000, 1000), at(-1, 1000, 1000), at(5, -4, "7"), record({ time: "x", bytes_sent: 9 })], span, 10);
    expect(bars[0]).toEqual({ sent: 11, received: 22 });
    expect(bars[9]).toEqual({ sent: 5, received: 6 });
    expect(totalTraffic(bars)).toEqual({ sent: 16, received: 28 });
  });

  it("has no bytes when there is no time", () => {
    expect(totalTraffic(trafficBars([record({ bytes_sent: 1 })], { from: now, to: now }, 3))).toEqual({ sent: 0, received: 0 });
  });
});

describe("deniedHosts", () => {
  it("counts the connections of a host, and shows the newest host first", () => {
    const at = (m: number) => new Date(now - m * minute).toISOString();
    const hosts = deniedHosts([
      record({ time: at(9), host: "A.example.com" }),
      record({ time: at(1), host: "a.example.com" }),
      record({ time: at(5), host: "b.example.com" }),
      record({ time: at(6), host: "", ip: "203.0.113.7", port: 22 }),
      record({ time: at(2), host: "a.example.com", decision: "allow" }),
    ]);
    expect(hosts.map((h) => [h.target, h.count, h.last.time])).toEqual([
      ["a.example.com:443", 2, at(1)],
      ["b.example.com:443", 1, at(5)],
      ["203.0.113.7:22", 1, at(6)],
    ]);
  });

  it("counts the records of a summary record", () => {
    expect(deniedHosts([record({}), record({ count: 40 }), record({ host: "*", count: 9 })]).map((h) => [h.target, h.count])).toEqual([["a.example.com:443", 41]]);
    expect(deniedHosts([record({ count: 7 })])[0].count).toBe(7);
  });

  it("leaves out the records that a rule does not change", () => {
    expect(
      deniedHosts([
        record({ path_type: "dns" }),
        record({ path_type: "host-port" }),
        record({ path_type: "udp" }),
        record({ path_type: "icmp", port: 0 }),
        record({ kind: "credential-misuse" }),
        record({ kind: "mcp-call", mcp_server: "x" }),
        record({ host: "", ip: "" }),
        record({ port: 0 }),
      ]),
    ).toEqual([]);
  });

  it("has a limit", () => {
    expect(deniedHosts(Array.from({ length: 40 }, (_, i) => record({ host: `h${i}.example.com` }))).length).toBe(8);
  });
});

it("finds the nearest point and a top with some space", () => {
  const points = [
    { t: 0, v: 1 },
    { t: 10, v: 1 },
    { t: 30, v: 1 },
  ];
  expect(nearest(points, 19)).toBe(1);
  expect(nearest(points, 21)).toBe(2);
  expect(nearest([], 5)).toBe(-1);
  expect(niceMax([])).toBeCloseTo(1.1);
  expect(niceMax([10, 100])).toBeCloseTo(110);
});
