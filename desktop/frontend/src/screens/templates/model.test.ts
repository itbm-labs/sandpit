import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { api, BuildInfo } from "../../lib/services.ts";
import {
  BaseLabel,
  buildState,
  buildTitle,
  canIncludeWorkspace,
  isRunning,
  joinLines,
  logFrom,
  MaxBuildLines,
  OfficialTemplates,
  parseBuildArgs,
  parseBuildEvent,
  parseExclude,
  refProblem,
  saveWarnings,
  shortDigest,
  spaceOf,
  splitTemplates,
  suggestRef,
  suggestTag,
} from "./model.ts";

// repo is the root folder of the Sandpit repository.
const repo = join(__dirname, "..", "..", "..", "..", "..");

describe("OfficialTemplates", () => {
  // The list is written by hand. This test reads the table of the
  // official agent templates in templates/embed.go, so that a new
  // template cannot be left out of the app.
  it("lists each official agent template", () => {
    const source = readFileSync(join(repo, "templates", "embed.go"), "utf8");
    const official = [...source.matchAll(/\{Name: "([a-z0-9-]+)", Agent: "[a-z0-9-]+"/g)].map((m) => m[1]);
    expect(official).toContain("docker-agent");
    expect([...OfficialTemplates]).toEqual(official);
  });
});

function tpl(ref: string, base?: string): api.Template {
  return {
    id: ref,
    ref,
    digest: "sha256:0123456789abcdef",
    in_use: false,
    pulled_at: "2026-01-01T00:00:00Z",
    size_bytes: 1,
    labels: base ? { [BaseLabel]: base } : null,
  };
}

function info(over: Partial<BuildInfo>): BuildInfo {
  return {
    id: "build-1",
    request: { context: "", dockerfile: "", tag: "", build_args: null, official: "codex" },
    started_at: "2026-01-01T00:00:00Z",
    done: false,
    exit_code: 0,
    cancelled: false,
    ...over,
  };
}

describe("splitTemplates", () => {
  it("puts templates with a base label into the saved list", () => {
    const { pulled, saved } = splitTemplates([tpl("b"), tpl("mine:1", "ghcr.io/x/codex:latest"), tpl("a")]);
    expect(pulled.map((t) => t.ref)).toEqual(["a", "b"]);
    expect(saved.map((t) => t.ref)).toEqual(["mine:1"]);
  });
});

describe("spaceOf", () => {
  it("gives the disk space and the shared part", () => {
    expect(spaceOf({ ...tpl("a"), disk_bytes: 100, shared_bytes: 70 })).toEqual({ disk: 100, shared: 70 });
    expect(spaceOf({ ...tpl("a"), disk_bytes: 100 })).toEqual({ disk: 100, shared: 0 });
    expect(spaceOf({ ...tpl("a"), disk_bytes: 100, shared_bytes: 170 })).toEqual({ disk: 100, shared: 100 });
  });

  it("adds the sizes of an older daemon", () => {
    expect(spaceOf({ ...tpl("a"), size_bytes: 5, base_disk_bytes: 7 })).toEqual({ disk: 12, shared: 0 });
    expect(spaceOf(tpl("a"))).toEqual({ disk: 1, shared: 0 });
  });
});

describe("shortDigest", () => {
  it("returns 12 hex characters", () => {
    expect(shortDigest("sha256:0123456789abcdef")).toBe("0123456789ab");
    expect(shortDigest("")).toBe("");
    expect(shortDigest(null)).toBe("");
  });
});

describe("refProblem", () => {
  it("finds the common mistakes", () => {
    expect(refProblem("my-template:1")).toBe("");
    expect(refProblem("  ")).not.toBe("");
    expect(refProblem("a b")).not.toBe("");
    expect(refProblem("a\u202eb")).not.toBe("");
    expect(refProblem("-x")).not.toBe("");
    expect(refProblem("a".repeat(1025))).not.toBe("");
  });
});

describe("parseBuildArgs", () => {
  it("reads KEY=VALUE lines", () => {
    expect(parseBuildArgs("A=1\n\n  B_2=x=y  \nEMPTY=")).toEqual({ args: ["A=1", "B_2=x=y", "EMPTY="], problem: "" });
  });
  it("refuses bad lines", () => {
    expect(parseBuildArgs("novalue").problem).not.toBe("");
    expect(parseBuildArgs("1A=x").problem).not.toBe("");
    expect(parseBuildArgs("A=\u0007").problem).not.toBe("");
    expect(parseBuildArgs(Array.from({ length: 65 }, (_, i) => `K${i}=1`).join("\n")).problem).not.toBe("");
  });
});

describe("parseExclude", () => {
  it("reads absolute and home paths", () => {
    expect(parseExclude("/opt/big\n~/.cache\n")).toEqual({ paths: ["/opt/big", "~/.cache"], problem: "" });
  });
  it("refuses paths that are not clean", () => {
    for (const p of ["/", "relative", "~", "~/", "/a/../b", "/a/", "/a//b", "~/./x", "/a\u0000b"]) {
      expect(parseExclude(p).problem, p).not.toBe("");
    }
    expect(parseExclude(Array.from({ length: 65 }, (_, i) => `/p${i}`).join("\n")).problem).not.toBe("");
  });
});

describe("sandbox checks", () => {
  it("allows the workspace only in mountless and clone mode", () => {
    expect(canIncludeWorkspace({ mode: "mountless" } as api.Sandbox)).toBe(true);
    expect(canIncludeWorkspace({ mode: "clone" } as api.Sandbox)).toBe(true);
    expect(canIncludeWorkspace({ mode: "direct" } as api.Sandbox)).toBe(false);
    expect(canIncludeWorkspace(null)).toBe(false);
  });
  it("finds a sandbox that runs", () => {
    expect(isRunning({ state: "running" } as api.Sandbox)).toBe(true);
    expect(isRunning({ state: "stopped" } as api.Sandbox)).toBe(false);
  });
  it("suggests names", () => {
    expect(suggestRef("Fix-Login")).toBe("fix-login:1");
    expect(suggestRef("!!!")).toBe("my-template:1");
    expect(suggestTag("/home/dev/My Tools/")).toBe("my-tools:1");
    expect(suggestTag("C:\\src\\agent")).toBe("agent:1");
  });
});

describe("builds", () => {
  it("tells the state", () => {
    expect(buildState(info({}))).toBe("running");
    expect(buildState(info({ done: true }))).toBe("succeeded");
    expect(buildState(info({ done: true, exit_code: 1 }))).toBe("failed");
    expect(buildState(info({ done: true, error: "no CLI" }))).toBe("failed");
    expect(buildState(info({ done: true, cancelled: true, exit_code: 130 }))).toBe("cancelled");
  });
  it("names a build", () => {
    expect(buildTitle(info({}).request)).toBe("codex");
    expect(buildTitle({ context: "/src", dockerfile: "", tag: "x:1", build_args: null, official: "" })).toBe("x:1");
    expect(buildTitle(null)).toBe("");
  });
});

describe("parseBuildEvent", () => {
  it("reads an event", () => {
    expect(parseBuildEvent({ id: "build-1", lines: ["a", 7], first: 3, done: true, exit_code: 2, error: "bad" })).toEqual({
      id: "build-1",
      lines: ["a", ""],
      first: 3,
      done: true,
      exitCode: 2,
      error: "bad",
    });
    expect(parseBuildEvent({ id: "build-1" })).toEqual({ id: "build-1", lines: [], first: -1, done: false, exitCode: 0, error: "" });
  });
  it("drops data that is not an event", () => {
    for (const v of [null, undefined, 1, "x", [], {}, { id: 1 }, { id: "" }, { id: "x".repeat(300) }]) {
      expect(parseBuildEvent(v)).toBeNull();
    }
  });
  it("keeps the last lines of a large event", () => {
    const lines = Array.from({ length: MaxBuildLines + 5 }, (_, i) => String(i));
    const ev = parseBuildEvent({ id: "b", lines, first: 10 });
    expect(ev?.lines.length).toBe(MaxBuildLines);
    expect(ev?.lines[0]).toBe("5");
    expect(ev?.first).toBe(15);
  });
  it("never throws on random data", () => {
    const pick = (i: number): unknown => [null, true, -1, 1.5, "s", [], {}, ["x"], { a: 1 }][i % 9];
    for (let i = 0; i < 500; i++) {
      const v = { id: i % 7 === 0 ? pick(i) : `b${i}`, lines: pick(i + 1), first: pick(i + 2), done: pick(i + 3), exit_code: pick(i + 4), error: pick(i + 5) };
      const ev = parseBuildEvent(v);
      if (ev) {
        expect(Array.isArray(ev.lines)).toBe(true);
        expect(ev.lines.every((l) => typeof l === "string")).toBe(true);
        expect(Number.isSafeInteger(ev.first)).toBe(true);
      }
    }
  });
});

describe("joinLines", () => {
  const ev = (first: number, lines: string[]) => ({ id: "b", lines, first, done: false, exitCode: 0, error: "" });

  it("joins a log and later events with no line twice", () => {
    let log = logFrom("b", ["0", "1", "2"], 0);
    log = joinLines(log, ev(1, ["1", "2", "3"]));
    log = joinLines(log, ev(0, ["0"]));
    log = joinLines(log, ev(4, ["4"]));
    expect(log.lines).toEqual(["0", "1", "2", "3", "4"]);
    expect(log.gap).toBe(false);
  });
  it("marks a gap", () => {
    const log = joinLines(logFrom("b", ["0"], 0), ev(5, ["5"]));
    expect(log.lines).toEqual(["0", "5"]);
    expect(log.gap).toBe(true);
  });
  it("joins the events after a gap with no line twice", () => {
    let log = joinLines(logFrom("b", ["0"], 0), ev(5, ["5", "6"]));
    expect(log).toMatchObject({ first: 0, end: 7 });
    log = joinLines(log, ev(6, ["6", "7"]));
    log = joinLines(log, ev(5, ["5"]));
    log = joinLines(log, ev(8, ["8"]));
    expect(log.lines).toEqual(["0", "5", "6", "7", "8"]);
    expect(log.end).toBe(9);
  });
  it("starts an empty log at the first event", () => {
    const log = joinLines(logFrom("b", [], 0), ev(0, ["a"]));
    expect(log).toMatchObject({ lines: ["a"], first: 0, gap: false });
  });
  it("adds all lines of an event with no index", () => {
    const log = joinLines(logFrom("b", ["a"], 0), ev(-1, ["a"]));
    expect(log.lines).toEqual(["a", "a"]);
  });
  it("keeps at most MaxBuildLines lines", () => {
    let log = logFrom("b", Array.from({ length: MaxBuildLines }, (_, i) => String(i)), 7);
    log = joinLines(log, ev(7 + MaxBuildLines, ["new"]));
    expect(log.lines.length).toBe(MaxBuildLines);
    expect(log.first).toBe(8);
    expect(log.lines[log.lines.length - 1]).toBe("new");
  });
});

describe("saveWarnings", () => {
  const sb = (warnings: unknown) => ({ warnings }) as unknown as api.Sandbox;
  it("returns the new warnings only", () => {
    expect(saveWarnings(sb(["old", "new", ""]), ["old"])).toEqual(["new"]);
    expect(saveWarnings(sb(null), [])).toEqual([]);
    expect(saveWarnings(null, [])).toEqual([]);
    expect(saveWarnings(sb("text"), [])).toEqual([]);
    expect(saveWarnings(sb([1, "a"]), [])).toEqual(["a"]);
  });
});
