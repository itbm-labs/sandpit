// The checks of the "New sandbox" dialog. The limits are those of the daemon
// (internal/sandbox/create.go).

import { describe, expect, it } from "vitest";
import { quote } from "./command.ts";
import { branchProblem, changedAdvanced, checkForm, CreateLimits, type Facts, type Form, newForm, parseArgs, parseBytes, parseEnv, pathProblem } from "./create.ts";

const facts: Facts = { windows: false, cpus: 8 };
const check = (over: Partial<Form>, f: Partial<Facts> = {}) => checkForm({ ...newForm(), workspace: "/w", ...over }, { ...facts, ...f });

describe("checkForm", () => {
  it("sends only what the user set", () => {
    expect(check({})).toEqual({ problems: {}, missing: {}, network: "", request: { agent: "claude", mode: "direct", start: true, workspace: "/w" } });
    expect(check({ workspace: " " }).missing).toEqual({ workspace: "Select the workspace folder." });
    expect(check({ mode: "mountless", workspace: "bad" })).toMatchObject({ problems: {}, missing: {}, request: { mode: "mountless" } });
    expect(check({ mode: "mountless" }).request.workspace).toBeUndefined();
  });

  it("makes the request with package caches", () => {
    expect(check({ caches: ["npm", "go"] }).request).toMatchObject({ caches: ["npm", "go"] });
    expect(check({ caches: ["npm"] }).request.cache_scope).toBeUndefined();
    expect(check({ caches: ["npm"], cacheScope: "all" }).request.cache_scope).toBe("all");
    // The scope alone changes nothing.
    expect(check({ cacheScope: "all" }).request).toEqual({ agent: "claude", mode: "direct", start: true, workspace: "/w" });
    expect(changedAdvanced({ ...newForm(), caches: ["npm"], cacheScope: "all" })).toBe(1);
    expect(check({ caches: ["npm"], kits: "ghcr.io/acme/kits/node:22" }).problems.caches).toContain("A sandbox with kits");
    expect(check({ caches: ["npm"], mode: "mountless" }).problems.caches).toContain("has no project");
    expect(check({ caches: ["npm"], mode: "mountless", cacheScope: "all" }).problems).toEqual({});
  });

  it("makes the request with each option", () => {
    const r = check({
      name: " box ",
      backend: "gvisor",
      display: "1280x800",
      start: false,
      template: "ghcr.io/acme/agent:1",
      cpus: "2",
      memory: "4g",
      disk: "512 MiB",
      env: "A=1\n# note\n\nB= two = 2 \r\n",
      args: "--resume 'the bug'",
      agentConfig: "off",
      mounts: [{ source: " ~/docs ", destination: "", readOnly: true }, { source: "/lib", destination: "/opt/lib/", readOnly: false }],
      shadows: "node_modules\n\n web/dist \n",
      worktree: "feature/login",
      network: "deny-all",
      sshAgent: true,
      sshKeys: ["SHA256:abc"],
      sshConfirm: false,
      mcp: false,
    });
    expect(r.problems).toEqual({});
    expect(r.network).toBe("deny-all");
    expect(r.request).toEqual({
      agent: "claude",
      mode: "direct",
      start: false,
      workspace: "/w",
      name: "box",
      backend: "gvisor",
      display: { width: 1280, height: 800 },
      template: "ghcr.io/acme/agent:1",
      resources: { cpus: 2, memory_bytes: 4 * 1024 ** 3, disk_bytes: 512 * 1024 ** 2 },
      env: { A: "1", B: " two = 2 " },
      agent_args: ["--resume", "the bug"],
      agent_config: false,
      mounts: [
        { source: "~/docs", destination: "", read_only: true },
        { source: "/lib", destination: "/opt/lib/" },
      ],
      shadows: ["node_modules", "web/dist"],
      worktree: "feature/login",
      ssh_agent: { enabled: true, keys: ["SHA256:abc"], confirm: false },
      mcp: false,
    });
  });

  it("leaves out the options that the mode does not have", () => {
    const over = { shadows: "../bad", worktree: "-bad", mounts: [{ source: "/d", destination: "", readOnly: false }] };
    const clone = check({ ...over, mode: "clone" });
    expect(clone.problems).toEqual({});
    expect(clone.request).toEqual({ agent: "claude", mode: "clone", start: true, workspace: "/w", mounts: [{ source: "/d", destination: "" }] });
    // Review mode takes only read-only folders.
    expect(check({ mounts: over.mounts, mode: "review" }).request.mounts).toEqual([{ source: "/d", destination: "", read_only: true }]);
  });

  it("uses a base template as the template", () => {
    expect(check({ base: "slim" })).toMatchObject({ problems: {}, request: { template: "slim" } });
    expect(check({ base: "full", display: "1280x800" })).toMatchObject({ problems: {}, request: { template: "full" } });
    // The daemon selects Full for a display when the user selects no base.
    expect(check({ display: "1280x800" })).toMatchObject({ problems: {}, request: { display: { width: 1280, height: 800 } } });
    expect(check({ base: "slim", display: "1280x800" }).problems).toEqual({ base: "A display needs the base template Full. Select Full or the default base template." });
    expect(check({ base: "slim", template: "a:1" }).problems.base).toContain("a template and a base template");
    expect(check({ base: "slim", kits: "ghcr.io/acme/kit:1" }).problems.base).toContain("comes from its first kit");
  });

  it("shares no configuration for a shell", () => {
    expect(check({ agentConfig: "share" }).request.agent_config).toBe(true);
    expect(check({ agent: "shell", agentConfig: "share" }).request).toEqual({ agent: "shell", mode: "direct", start: true, workspace: "/w" });
    expect(changedAdvanced({ ...newForm(), agentConfig: "share" })).toBe(1);
    expect(changedAdvanced({ ...newForm(), agent: "shell", agentConfig: "share" })).toBe(0);
  });

  it("finds a mistake in each field", () => {
    const problems = (over: Partial<Form>, f: Partial<Facts> = {}) => check(over, f).problems;
    expect(problems({ workspace: "src/app" })).toEqual({ workspace: "Start the folder with / or ~/." });
    expect(problems({ name: "a_b" })).toEqual({ name: "Use only letters, digits, hyphens and periods." });
    expect(problems({ cpus: "1.5" })).toEqual({ cpus: "Give a whole number, for example 4." });
    expect(problems({ cpus: "0" }).cpus).toBeTruthy();
    expect(problems({ cpus: "9" })).toEqual({ cpus: "This computer has 8 CPUs." });
    expect(problems({ cpus: "9" }, { cpus: 0 })).toEqual({});
    expect(problems({ memory: "lots" })).toEqual({ memory: "Give a size, for example 8g or 512m." });
    expect(problems({ disk: "63m" })).toEqual({ disk: "Give at least 64m." });
    expect(problems({ template: "a b" }).template).toContain("not a valid template");
    expect(problems({ template: "a:1", kits: "ghcr.io/acme/kit:1" }).template).toContain("Remove the template or the kits.");
    expect(problems({ kits: "a=b" }).kits).toContain("Line 1:");
    expect(problems({ worktree: "a b" }).worktree).toContain("Git branch");
    expect(problems({ sshAgent: true })).toEqual({ sshAgent: "Select at least one key." });
    expect(problems({ sshAgent: true, sshKeys: Array.from({ length: 17 }, (_, i) => `k${i}`) }).sshAgent).toContain("at most 16");
  });

  it("checks the extra folders as the daemon does", () => {
    const m = (source: string, destination = "") => check({ mounts: [{ source, destination, readOnly: false }] }).problems.mounts;
    expect(m("/data")).toBeUndefined();
    expect(m("/data", "/opt/data")).toBeUndefined();
    expect(m("/data", "/process")).toBeUndefined();
    expect(m("")).toBe("Select the folder, or remove the row.");
    expect(m("data")).toBe("Start the folder with / or ~/.");
    expect(m("/data", "opt")).toContain("must start with /");
    expect(m("/data", "/x/..")).toContain("must not be only /");
    for (const p of ["/proc", "/dev/shm", "/run", "/etc", "/etc/hosts", "/run/sandpit/x", "/opt/../sys"]) {
      expect(m("/data", p), p).toContain("The sandbox needs its system path");
    }
    const rows = [{ source: "/a", destination: "", readOnly: false }, { source: "", destination: "", readOnly: false }];
    expect(check({ mounts: rows }).problems.mounts).toBe("Select folder 2, or remove the row.");
    expect(check({ mounts: [rows[0], { ...rows[0], destination: "/proc" }] }).problems.mounts).toMatch(/^Folder 2: /);
    expect(check({ mounts: Array.from({ length: CreateLimits.maxMounts + 1 }, () => rows[0]) }).problems.mounts).toContain("at most 32");
  });

  it("checks the shadow folders", () => {
    const s = (shadows: string) => check({ shadows }).problems.shadows;
    expect(s("node_modules\n./dist/")).toBeUndefined();
    for (const bad of ["/abs", "..", "a/../../b", ".", "~/x"]) {
      expect(s(bad), bad).toContain("is not a path in the workspace");
    }
    expect(s("dist\n./dist/")).toBe("“dist” is in the list two times.");
  });
});

describe("pathProblem", () => {
  it("knows the paths of each system", () => {
    expect(pathProblem("~/x", "the folder", facts)).toBe("");
    expect(pathProblem("~dev/x", "the folder", facts)).toBe("Start the folder with / or ~/.");
    const win = { ...facts, windows: true };
    for (const p of ["C:\\src", "c:/src", "~\\src", "~/src", "\\\\server\\share"]) {
      expect(pathProblem(p, "the folder", win), p).toBe("");
    }
    expect(pathProblem("/src", "the folder", win)).toContain("with a drive");
    expect(pathProblem("/a\u202eb", "the folder", facts)).toContain("invisible characters");
    expect(pathProblem(`/${"é".repeat(2048)}`, "the folder", facts)).toContain("4096 bytes");
  });
});

describe("parseBytes", () => {
  it("reads the sizes of the CLI", () => {
    const g = 1024 ** 3;
    expect(["1024", "512k", "512m", "4g", "4GiB", "4GB", " 1t ", "1.5G", "4 g", "0"].map(parseBytes)).toEqual([1024, 512 * 1024, 512 * 1024 ** 2, 4 * g, 4 * g, 4 * g, 1024 * g, 1.5 * g, 4 * g, 0]);
    for (const bad of ["", "g", "-1g", "1e3", "4x", "4gg", "9999999999999t", "٤g"]) {
      expect(parseBytes(bad), bad).toBeNull();
    }
  });
});

describe("parseEnv", () => {
  it("never tells a value", () => {
    for (const bad of ["hunter2", "1A=hunter2", "A B=hunter2", "A=1\nA=hunter2", `A=${"hunter2".repeat(5000)}`, "=hunter2"]) {
      const r = parseEnv(bad);
      expect(r.problem, bad.slice(0, 20)).toMatch(/^Line \d+: /);
      expect(r.problem).not.toContain("hunter2");
      expect(r.env).toEqual({});
    }
  });

  it("takes names that an object has", () => {
    expect(parseEnv("constructor=1\ntoString=2")).toEqual({ env: { constructor: "1", toString: "2" }, problem: "" });
  });

  it("counts the variables", () => {
    const lines = Array.from({ length: CreateLimits.maxEnv + 1 }, (_, i) => `V${i}=x`);
    expect(parseEnv(lines.join("\n")).problem).toContain("at most 256");
    expect(parseEnv(lines.slice(1).join("\n")).problem).toBe("");
  });
});

describe("parseArgs", () => {
  it("splits as a shell does", () => {
    expect(parseArgs("")).toEqual({ args: [], problem: "" });
    expect(parseArgs(` a  'b c' "d \\"e\\" \\n" f\\ g '' x"y"'z' $HOME *.go `).args).toEqual(["a", "b c", 'd "e" \\n', "f g", "", "xyz", "$HOME", "*.go"]);
    expect(parseArgs("'a").problem).toBe("Close the quote '.");
    expect(parseArgs('a "b').problem).toBe('Close the quote ".');
    expect(parseArgs("a\\").problem).toContain("backslash");
    expect(parseArgs("x ".repeat(CreateLimits.maxArgs + 1)).problem).toContain("at most 256");
  });

  it("reads each argument that the command shows", () => {
    const pieces = [" ", "'", '"', "\\", "$", "a", "é", "-", "=", "\t", "~", "*"];
    let seed = 3;
    for (let i = 0; i < 300; i++) {
      const args = Array.from({ length: 1 + (i % 4) }, () => {
        let s = "";
        for (let j = 0; j < 5; j++) {
          seed = (seed * 1103515245 + 12345) % 2147483648;
          s += seed % 3 === 0 ? "" : pieces[seed % pieces.length];
        }
        return s;
      });
      expect(parseArgs(args.map((a) => quote(a, false)).join(" "))).toEqual({ args, problem: "" });
    }
  });
});

describe("branchProblem", () => {
  it("finds the names that Git does not take", () => {
    for (const ok of ["", "main", "feature/login", "fix-#12", "a.b", "日本"]) {
      expect(branchProblem(ok), ok).toBe("");
    }
    for (const bad of ["-x", "x.", "a..b", "a//b", "/a", "a/", ".a", "a/.b", "a b", "a~1", "a^", "a:b", "a?", "a*", "a[", "a\\b", "a.lock", "x".repeat(256)]) {
      expect(branchProblem(bad), bad).not.toBe("");
    }
  });
});

describe("changedAdvanced", () => {
  it("counts the options that the user changed and that apply", () => {
    const f = newForm();
    expect(changedAdvanced(f)).toBe(0);
    f.cpus = " ";
    f.name = "box";
    expect(changedAdvanced(f)).toBe(0);
    Object.assign(f, { cpus: "2", mcp: false, sshAgent: true, mounts: [{ source: "", destination: "", readOnly: false }], shadows: "a" });
    expect(changedAdvanced(f)).toBe(5);
    f.mode = "clone";
    expect(changedAdvanced(f)).toBe(4);
  });
});
