import { describe, expect, it } from "vitest";
import type { api, logs } from "../../lib/services.ts";
import {
  appendLines,
  backendOptions,
  counterText,
  cpuText,
  defaultsForm,
  defaultsUpdate,
  doctorBadge,
  doctorSummary,
  editorBase,
  editorProblem,
  GiB,
  gibText,
  MaxLogLines,
  MiB,
  parseCPUs,
  parseSize,
  parseTimeout,
  MaxSinkHeaders,
  MaxSinkHeaderValue,
  MaxTokenRows,
  passes,
  PluginStateText,
  sinkNamesProblem,
  SinkStateText,
  sinkTakesCredential,
  sinkValueProblem,
  stateText,
  RemoteCommands,
  sortTokens,
  tokenExpiry,
  tokenScopeBadge,
  TokenScopeText,
} from "./model.ts";
import { allSections, findSection, registerSection } from "./sections.ts";

const settings: api.DaemonSettings = {
  backend: "auto",
  file: "/home/dev/.config/sandpit/settings.yaml",
  resources: { cpus: 4, memory_bytes: 8 * GiB, disk_bytes: 64 * GiB },
};

describe("sizes", () => {
  it("shows sizes in GiB", () => {
    expect(gibText(8 * GiB)).toBe("8");
    expect(gibText(1.5 * GiB)).toBe("1.5");
    expect(gibText(GiB / 3)).toBe("0.33");
    expect(gibText(0)).toBe("");
    expect(gibText(null)).toBe("");
    expect(cpuText(0)).toBe("");
    expect(cpuText(2)).toBe("2");
  });
  it("reads sizes and checks the limits", () => {
    expect(parseSize("", 256 * MiB, "memory")).toEqual({ bytes: 0, problem: "" });
    expect(parseSize("0", 256 * MiB, "memory")).toEqual({ bytes: 0, problem: "" });
    expect(parseSize("0.25", 256 * MiB, "memory")).toEqual({ bytes: 256 * MiB, problem: "" });
    expect(parseSize("0.1", 256 * MiB, "memory").problem).toContain("256 MiB");
    expect(parseSize("0.5", GiB, "disk size").problem).toContain("1 GiB");
    expect(parseSize("2000000", GiB, "disk size").problem).toContain("1 PiB");
    expect(parseSize("-1", GiB, "disk size").problem).not.toBe("");
    expect(parseSize("1e3", GiB, "disk size").problem).not.toBe("");
  });
  it("reads CPUs", () => {
    expect(parseCPUs("")).toEqual({ cpus: 0, problem: "" });
    expect(parseCPUs("8")).toEqual({ cpus: 8, problem: "" });
    expect(parseCPUs("257").problem).not.toBe("");
    expect(parseCPUs("1.5").problem).not.toBe("");
  });
});

describe("defaultsUpdate", () => {
  it("sends only the changed fields", () => {
    const f = defaultsForm(settings);
    expect(f).toEqual({ backend: "auto", cpus: "4", memory: "8", disk: "64", agentConfig: false });
    expect(defaultsUpdate(settings, f)).toEqual({ update: null, problem: "" });
    expect(defaultsUpdate(settings, { ...f, agentConfig: true }).update).toEqual({ agent_config: "share" });
    const shared = { ...settings, agent_config: "share" };
    expect(defaultsUpdate(shared, defaultsForm(shared)).update).toBeNull();
    expect(defaultsUpdate(shared, f).update).toEqual({ agent_config: "off" });
    expect(defaultsUpdate(settings, { ...f, backend: "libkrun" }).update).toEqual({ backend: "libkrun" });
    expect(defaultsUpdate(settings, { ...f, memory: "16" }).update).toEqual({ resources: { memory_bytes: 16 * GiB } });
    expect(defaultsUpdate(settings, { ...f, cpus: "", disk: "" }).update).toEqual({ resources: { cpus: 0, disk_bytes: 0 } });
  });
  it("keeps a rounded size that did not change", () => {
    const s = { ...settings, resources: { memory_bytes: GiB / 3 } };
    expect(defaultsUpdate(s, defaultsForm(s)).update).toBeNull();
  });
  it("tells a problem", () => {
    const f = defaultsForm(settings);
    expect(defaultsUpdate(settings, { ...f, backend: "qemu" }).problem).not.toBe("");
    expect(defaultsUpdate(settings, { ...f, cpus: "x" }).problem).not.toBe("");
    expect(defaultsUpdate(settings, { ...f, memory: "0.1" })).toMatchObject({ update: null });
  });
});

describe("backendOptions", () => {
  const info = {
    backends: [
      { name: "gvisor", available: true },
      { name: "vz", available: false, reason: "vz runs only on macOS" },
    ],
  } as api.SystemInfo;
  it("lists the backends of the daemon with their reasons", () => {
    const opts = backendOptions(info, "auto");
    expect(opts.map((o) => o.value)).toEqual(["auto", "gvisor", "vz"]);
    expect(opts[2]).toMatchObject({ available: false, reason: "vz runs only on macOS" });
  });
  it("keeps the current backend", () => {
    expect(backendOptions(info, "openvmm").map((o) => o.value)).toEqual(["auto", "gvisor", "vz", "openvmm"]);
    expect(backendOptions(null, "auto").map((o) => o.value)).toEqual(["auto"]);
  });
});

describe("parseTimeout", () => {
  it("takes 1 to 86400 seconds", () => {
    expect(parseTimeout("60")).toEqual({ seconds: 60, problem: "" });
    expect(parseTimeout("1").problem).toBe("");
    expect(parseTimeout("86400").problem).toBe("");
    for (const t of ["0", "86401", "", "1.5", "-3", "abc"]) {
      expect(parseTimeout(t).problem, t).not.toBe("");
    }
  });
});

describe("editor", () => {
  const names = ["code", "cursor", "zed"];
  it("finds the command name of a path", () => {
    expect(editorBase("/usr/local/bin/code")).toBe("code");
    expect(editorBase("C:\\Tools\\Cursor.EXE")).toBe("cursor");
    expect(editorBase("C:\\Tools\\Code - Insiders.exe")).toBe("code-insiders");
    expect(editorBase("C:\\Tools\\VSCodium.exe")).toBe("codium");
    expect(editorBase("/usr/bin/devin-desktop")).toBe("windsurf");
  });
  it("checks a program file", () => {
    expect(editorProblem("/usr/local/bin/zed", names)).toBe("");
    expect(editorProblem("C:\\Program Files\\Code.exe", names)).toBe("");
    expect(editorProblem("/home/dev/src/Dockerfile", names)).toContain("code, cursor, zed");
    expect(editorProblem("code", names)).not.toBe("");
  });
});

describe("log", () => {
  const line = (level: string): logs.Line => ({ level, message: level });
  it("filters by level and keeps lines with no level", () => {
    expect(passes(line("DEBUG"), "info")).toBe(false);
    expect(passes(line("INFO"), "info")).toBe(true);
    expect(passes(line("INFO"), "warn")).toBe(false);
    expect(passes(line("WARN"), "warn")).toBe(true);
    expect(passes(line("ERROR"), "error")).toBe(true);
    expect(passes(line(""), "error")).toBe(true);
    expect(passes(line("DEBUG"), "all")).toBe(true);
  });
  it("keeps the last lines", () => {
    const many = Array.from({ length: MaxLogLines }, (_, i) => line(String(i)));
    const out = appendLines(many, [line("new")]);
    expect(out.length).toBe(MaxLogLines);
    expect(out[out.length - 1].message).toBe("new");
    expect(appendLines([], null)).toEqual([]);
  });
});

describe("doctor", () => {
  it("counts the checks", () => {
    const checks = [
      { name: "a", status: "ok", message: "" },
      { name: "b", status: "warn", message: "" },
      { name: "c", status: "fail", message: "" },
      { name: "d", status: "info", message: "" },
    ];
    expect(doctorSummary(checks)).toBe("1 OK, 1 warning, 1 failed");
    expect(doctorBadge("fail")).toBe("bad");
    expect(doctorBadge("strange")).toBe("warn");
  });
});

describe("sections", () => {
  it("sorts the parts and refuses a bad id", () => {
    const C = () => null;
    registerSection({ id: "zz-test", title: "Last", order: 1000, component: C });
    registerSection({ id: "aa-test", title: "First", order: -1, component: C });
    const ids = allSections().map((s) => s.id);
    expect(ids[0]).toBe("aa-test");
    expect(ids[ids.length - 1]).toBe("zz-test");
    expect(findSection("aa-test")?.title).toBe("First");
    expect(() => registerSection({ id: "Bad/id", title: "x", order: 1, component: C })).toThrow();
  });
});

describe("tokens", () => {
  const now = Date.parse("2026-12-01T12:00:00Z");
  const tok = (p: Partial<api.Token>): api.Token => ({ id: "t", name: "n", scope: "read" as api.TokenScope, created_at: "2026-11-01T00:00:00Z", ...p });

  it("tells the expiry of a token", () => {
    expect(tokenExpiry(tok({}), now)).toEqual({ text: "Never", expired: false });
    expect(tokenExpiry(tok({ expires_at: null }), now)).toEqual({ text: "Never", expired: false });
    expect(tokenExpiry(tok({ expires_at: "not a time" }), now)).toEqual({ text: "Never", expired: false });
    expect(tokenExpiry(tok({ expires_at: "2026-12-02T00:00:00Z" }), now)).toEqual({ text: "2026-12-02T00:00:00Z", expired: false });
    expect(tokenExpiry(tok({ expires_at: "2026-12-01T12:00:00Z" }), now).expired).toBe(true);
    expect(tokenExpiry(tok({ expires_at: "2026-11-30T00:00:00Z" }), now, () => "formatted")).toEqual({ text: "formatted", expired: true });
  });

  it("sorts the tokens by name and ID, and keeps at most MaxTokenRows", () => {
    const list = [tok({ id: "b", name: "web" }), tok({ id: "a", name: "web" }), tok({ id: "c", name: "ci" })];
    expect(sortTokens(list).map((t) => t.id)).toEqual(["c", "a", "b"]);
    expect(list.map((t) => t.id)).toEqual(["b", "a", "c"]);
    expect(sortTokens(null)).toEqual([]);
    const many = Array.from({ length: MaxTokenRows + 5 }, (_, i) => tok({ id: `t${i}`, name: `n${String(i).padStart(5, "0")}` }));
    expect(sortTokens(many).length).toBe(MaxTokenRows);
  });

  it("names the scopes and the commands", () => {
    expect(tokenScopeBadge("admin")).toBe("warn");
    expect(tokenScopeBadge("run")).toBe("info");
    expect(tokenScopeBadge("read")).toBe("");
    expect(tokenScopeBadge("strange")).toBe("");
    expect(Object.keys(TokenScopeText).sort()).toEqual(["admin", "read", "run"]);
    expect(RemoteCommands.token).toBe("sandpit token create NAME --scope SCOPE");
    expect(RemoteCommands.tlsClient).toBe("sandpit system tls client create NAME --scope SCOPE");
  });
});

describe("event sinks and plug-ins", () => {
  it("knows the sinks that take a credential", () => {
    expect(sinkTakesCredential({ type: "otlp" as api.EventSinkType })).toBe(true);
    expect(sinkTakesCredential({ type: "http" as api.EventSinkType })).toBe(true);
    expect(sinkTakesCredential({ type: "jsonl" as api.EventSinkType })).toBe(false);
    expect(sinkTakesCredential({ type: "syslog" as api.EventSinkType })).toBe(false);
    expect(sinkTakesCredential({ type: undefined as unknown as api.EventSinkType })).toBe(false);
  });

  it("labels the states, and marks an unknown state", () => {
    expect(stateText(SinkStateText, "failing")).toEqual({ label: "Failing", badge: "bad", help: SinkStateText.failing.help });
    expect(stateText(PluginStateText, "running")).toEqual({ label: "Running", badge: "ok" });
    expect(stateText(PluginStateText, "starting")).toEqual({ label: "starting", badge: "warn" });
    expect(stateText(PluginStateText, undefined)).toEqual({ label: "Unknown", badge: "warn" });
    expect(stateText(SinkStateText, "toString")).toEqual({ label: "toString", badge: "warn" });
  });

  it("checks the header names with the rules of the daemon", () => {
    expect(sinkNamesProblem(["Authorization", "X-Api-Key"])).toBe("");
    expect(sinkNamesProblem([])).toBe("Add at least one header.");
    expect(sinkNamesProblem(Array.from({ length: MaxSinkHeaders + 1 }, (_, i) => `X-H${i}`))).toContain("at most 16");
    expect(sinkNamesProblem(["-bad"])).toContain("starts with a letter or a digit");
    expect(sinkNamesProblem(["X Space"])).toContain("letters, digits");
    expect(sinkNamesProblem(["a".repeat(65)])).toContain("1 to 64");
    expect(sinkNamesProblem(["Host"])).toContain("sets the header Host itself");
    expect(sinkNamesProblem(["grpc-timeout"])).toContain("gRPC");
    expect(sinkNamesProblem(["x-trace-bin"])).toContain("gRPC");
    expect(sinkNamesProblem(["X-Key", "x-key"])).toContain("more than once");
  });

  it("checks a header value, and never puts it in the problem", () => {
    expect(sinkValueProblem("Authorization", "Bearer abc")).toBe("");
    expect(sinkValueProblem("Authorization", "")).toBe("Type the value of the header Authorization.");
    for (const bad of ["SecretOne\n", " SecretTwo", "SecretThree ", "caf\u00e9Secret", "x".repeat(MaxSinkHeaderValue + 1)]) {
      const p = sinkValueProblem("Authorization", bad);
      expect(p).toContain("printable ASCII");
      expect(p).not.toContain("Secret");
    }
  });

  it("formats the counters", () => {
    expect(counterText(0)).toBe("0");
    expect(counterText(18234)).toBe("18,234");
    expect(counterText(undefined)).toBe("-");
    expect(counterText(-1)).toBe("-");
    expect(counterText(Number.NaN)).toBe("-");
  });
});
