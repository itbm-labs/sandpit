import { describe, expect, it } from "vitest";
import { formatAgo, formatBytes, formatPercent, formatTime, nameClass, plural, splitPath } from "./format.ts";

describe("format", () => {
  it("formats bytes", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1023)).toBe("1023 B");
    expect(formatBytes(1536)).toBe("1.50 KiB");
    expect(formatBytes(1.4 * 1024 ** 3)).toBe("1.40 GiB");
    expect(formatBytes(64 * 1024 ** 3)).toBe("64.0 GiB");
    expect(formatBytes(300 * 1024 ** 2)).toBe("300 MiB");
    expect(formatBytes(undefined)).toBe("");
    expect(formatBytes(-1)).toBe("");
    expect(formatBytes(Number.NaN)).toBe("");
  });

  it("formats percentages", () => {
    expect(formatPercent(0)).toBe("0.0 %");
    expect(formatPercent(3.25)).toBe("3.3 %");
    expect(formatPercent(23.4)).toBe("23 %");
    expect(formatPercent(-5)).toBe("0.0 %");
    expect(formatPercent(null)).toBe("");
  });

  it("formats ages", () => {
    const now = Date.parse("2026-12-13T10:00:00Z");
    expect(formatAgo("2026-12-13T09:59:30Z", now)).toBe("30 s ago");
    expect(formatAgo("2026-12-13T09:55:00Z", now)).toBe("5 min ago");
    expect(formatAgo("2026-12-13T07:00:00Z", now)).toBe("3 h ago");
    expect(formatAgo("2026-12-10T10:00:00Z", now)).toBe("3 d ago");
    expect(formatAgo("not a time", now)).toBe("");
    expect(formatAgo(null, now)).toBe("");
  });

  it("formats times", () => {
    expect(formatTime("2026-12-13T10:00:00Z")).toMatch(/2026/);
    expect(formatTime("2026-12-13T10:00:07Z")).not.toContain(":07");
    expect(formatTime("2026-12-13T10:00:07Z", true)).toMatch(/:00:07$/);
    expect(formatTime("bad")).toBe("");
  });

  it("makes plurals", () => {
    expect(plural(1, "sandbox", "sandboxes")).toBe("1 sandbox");
    expect(plural(0, "sandbox", "sandboxes")).toBe("0 sandboxes");
    expect(plural(1994, "request", "requests")).toBe("1,994 requests");
  });

  it("keeps a long name whole in a table", () => {
    expect(nameClass("claude-sandpit")).toBe("cell-clip name");
    expect(nameClass("claude-authentication-service-two")).toBe("cell-clip name long");
  });

  it.each([
    ["/home/dev/src/web", "/home/dev/src/", "web"],
    ["/home/dev/src/web/", "/home/dev/src/", "web/"],
    ["C:\\Users\\dev\\web", "C:\\Users\\dev\\", "web"],
    ["/web", "/", "web"],
    ["web", "", "web"],
    ["/", "", "/"],
    ["//", "/", "/"],
    ["", "", ""],
  ])("splits the path %j", (path, head, tail) => {
    expect(splitPath(path)).toEqual([head, tail]);
  });
});
