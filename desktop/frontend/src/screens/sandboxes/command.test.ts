import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { commandsOf, quote, sizeArg } from "./command.ts";
import { parseBytes } from "./create.ts";

interface Case {
  name: string;
  request: api.SandboxCreate;
  network?: "allow-all" | "deny-all";
  commands: string[];
}

const repo = join(__dirname, "..", "..", "..", "..", "..");
const cases = JSON.parse(readFileSync(join(repo, "internal", "cli", "testdata", "desktop-create.json"), "utf8")) as Case[];

const of = (request: Partial<api.SandboxCreate>, over: object = {}) =>
  commandsOf({ request: { agent: "claude", mode: "direct" as api.WorkspaceMode, start: true, ...request }, network: "" as never, host: "", windows: false, ...over });

describe("the commands of the CLI", () => {
  // The tests of the CLI run the same commands and compare the requests.
  it.each(cases)("$name", (c) => {
    expect(commandsOf({ request: c.request, network: (c.network ?? "") as never, host: "", windows: false })).toEqual({ lines: c.commands, problem: "" });
  });

  it("names another daemon in each command", () => {
    expect(of({ workspace: "/srv/app" }, { host: "unix:///run/my box.sock", network: "deny-all" }).lines).toEqual([
      "sandpit --host 'unix:///run/my box.sock' create claude /srv/app --name claude-app --no-start &&",
      "sandpit --host 'unix:///run/my box.sock' policy deny network '**' --sandbox claude-app &&",
      "sandpit --host 'unix:///run/my box.sock' start claude-app",
    ]);
  });

  // The rule and the start must never go to another sandbox.
  it("takes a name that no other sandbox has", () => {
    const names = (taken: string[], over = {}) => of({ workspace: "/srv/app", ...over }, { network: "allow-all", taken }).lines.map((l) => /(?:--name|--sandbox|start) (\S+)/.exec(l)?.[1]);
    expect(names(["claude-other"])).toEqual(["claude-app", "claude-app", "claude-app"]);
    expect(names(["claude-app", "claude-app-2"])).toEqual(["claude-app-3", "claude-app-3", "claude-app-3"]);
    // The dialog has a note about a typed name, and the create fails.
    expect(names(["box"], { name: "box" })).toEqual(["box", "box", "box"]);
    expect(of({ workspace: "/srv/app" }, { taken: ["claude-app"] }).lines).toEqual(["sandpit create claude /srv/app"]);
  });

  it("stops after a command that fails, also in PowerShell", () => {
    expect(of({ workspace: "C:\\app" }, { network: "deny-all", windows: true }).lines).toEqual([
      "sandpit create claude C:\\app --name claude-app --no-start; if ($?) {",
      "  sandpit policy deny network '**' --sandbox claude-app; if ($?) {",
      "    sandpit start claude-app",
      "  }",
      "}",
    ]);
    expect(of({ workspace: "C:\\app", start: false }, { network: "deny-all", windows: true }).lines).toEqual([
      "sandpit create claude C:\\app --name claude-app --no-start; if ($?) {",
      "  sandpit policy deny network '**' --sandbox claude-app",
      "}",
    ]);
  });

  it("uses the quotes of PowerShell on Windows", () => {
    const r = of(
      {
        workspace: "~\\it's mine",
        env: { LIST: "a,b", N: "1" },
        mounts: [{ source: "C:\\Users\\dev\\docs", destination: "/docs", read_only: true }],
      },
      { windows: true },
    );
    expect(r.lines).toEqual(["sandpit create claude '~/it''s mine' --env 'LIST=a,b' --env N=1 --mount C:\\Users\\dev\\docs:/docs:ro"]);
  });

  it("tells when the CLI cannot do the same", () => {
    expect(of({ workspace: "/w", mounts: [{ source: "/a:b", destination: "" }] }).problem).toContain("a colon in its path");
    expect(of({ workspace: "/w", mounts: [{ source: "/a", destination: "/x:y" }] }).lines).toEqual([]);
  });
});

describe("quote", () => {
  it("gives a shell the same text again", () => {
    const pieces = ["", " ", "'", '"', "\\", "$", "`", "~", "*", "#", "!", "&", ";", "|", "\n", "\t", "=", "-", "a", "é", "漢", "{", "}", "(", "[", "?", "%", "^", "<", ">"];
    const texts: string[] = [];
    let seed = 7;
    for (let i = 0; i < 200; i++) {
      let s = "";
      for (let j = 0; j < i % 9; j++) {
        seed = (seed * 1103515245 + 12345) % 2147483648;
        s += pieces[seed % pieces.length];
      }
      texts.push(s);
    }
    const out = execFileSync("sh", ["-c", `printf '%s\\0' ${texts.map((t) => quote(t, false)).join(" ")}`], { encoding: "utf8" });
    expect(out.split("\0").slice(0, -1)).toEqual(texts);
  });
});

describe("sizeArg", () => {
  it("keeps each byte", () => {
    expect([1024 ** 4, 3 * 1024 ** 3, 1536 * 1024 ** 2, 1024, 1500, 68719476737].map(sizeArg)).toEqual(["1TiB", "3GiB", "1536MiB", "1KiB", "1500", "68719476737"]);
    for (const n of [64 * 1024 ** 2, 1024 ** 3 + 1, 5 * 1024 ** 3 + 1024]) {
      expect(parseBytes(sizeArg(n))).toBe(n);
    }
  });
});
