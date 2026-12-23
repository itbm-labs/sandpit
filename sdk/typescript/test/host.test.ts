import { readFileSync } from "node:fs";
import fc from "fast-check";
import { describe, expect, it } from "vitest";
import { HostError } from "../src/errors.js";
import {
  dialStdioArgs,
  formatHost,
  isRemoteHost,
  parseHost,
  parsePipeHost,
  sshArgs,
  sshCommandArgs,
} from "../src/host.js";

// The vectors come from the Go SDK: a test ran parseHost of pkg/client on
// Linux for each input and wrote the result. The TypeScript SDK must give
// the same host, the same ssh arguments and the same error text.
interface Vector {
  in: string;
  ok: boolean;
  kind?: string;
  socket?: string;
  user?: string;
  hostname?: string;
  port?: string;
  string?: string;
  args?: string[];
  err?: string;
}

const vectors = JSON.parse(
  readFileSync(new URL("./testdata/host-vectors.json", import.meta.url), "utf8"),
) as Vector[];

describe("parseHost", () => {
  it("has the Go vectors", () => {
    expect(vectors.length).toBeGreaterThan(500);
    expect(vectors.filter((v) => v.ok).length).toBeGreaterThan(100);
  });

  it("gives the same result as the Go SDK", () => {
    const bad: string[] = [];
    for (const v of vectors) {
      let got: unknown;
      try {
        const h = parseHost(v.in, { platform: "linux" });
        got = {
          ok: true,
          kind: h.kind,
          socket: h.socket,
          user: h.user,
          hostname: h.hostname,
          port: h.port,
          string: formatHost(h),
          args: h.kind === "ssh" ? dialStdioArgs(h) : undefined,
        };
      } catch (err) {
        if (!(err instanceof HostError)) {
          bad.push(`${JSON.stringify(v.in)}: threw ${String(err)}`);
          continue;
        }
        got = { ok: false, err: err.message };
      }
      const want = v.ok
        ? {
            ok: true,
            kind: v.kind,
            socket: v.socket ?? "",
            user: v.user ?? "",
            hostname: v.hostname ?? "",
            port: v.port ?? "",
            string: v.string,
            args: v.args,
          }
        : { ok: false, err: v.err };
      try {
        expect(got).toEqual(want);
      } catch {
        bad.push(`${JSON.stringify(v.in)}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("never puts a password in an error", () => {
    for (const host of ["ssh://me:hunter2@server", "tcp://me:hunter2@server:7443", "ftp://me:hunter2@server"]) {
      expect(() => parseHost(host, { platform: "linux" })).toThrow(HostError);
      try {
        parseHost(host, { platform: "linux" });
      } catch (err) {
        expect((err as Error).message).not.toContain("hunter2");
      }
    }
  });

  it("marks an unknown scheme", () => {
    try {
      parseHost("http://server", { platform: "linux" });
      expect.unreachable();
    } catch (err) {
      expect(err).toBeInstanceOf(HostError);
      expect((err as HostError).unknownScheme).toBe(true);
    }
    try {
      parseHost("ssh://-x", { platform: "linux" });
      expect.unreachable();
    } catch (err) {
      expect((err as HostError).unknownScheme).toBe(false);
    }
  });

  it("refuses an empty host", () => {
    expect(() => parseHost("  ")).toThrow(/resolveHost/);
  });

  it("reads a named pipe only on Windows", () => {
    const h = parseHost("npipe:////./pipe/sandpitd-test", { platform: "win32" });
    expect(h).toEqual({ kind: "local", socket: "\\\\.\\pipe\\sandpitd-test", user: "", hostname: "", port: "" });
    expect(formatHost(h)).toBe("npipe:////./pipe/sandpitd-test");
    expect(parseHost("npipe://./pipe/x", { platform: "win32" }).socket).toBe("\\\\.\\pipe\\x");
    expect(() => parseHost("npipe:////./pipe/x", { platform: "linux" })).toThrow(/only on Windows/);
    for (const bad of ["npipe:////server/pipe/x", "npipe:////./pipe/", "npipe:////./pipe/a\\b", "npipe:////./pipe/a/b"]) {
      expect(() => parseHost(bad, { platform: "win32" }), bad).toThrow(HostError);
    }
    expect(() => parsePipeHost("npipe:////./pipe/" + "x".repeat(300))).toThrow();
  });

  it("accepts only ssh hosts whose words cannot be ssh options", () => {
    const word = fc.string({ unit: fc.constantFrom(..."ab-._@:/[]1 %+=,;$\\"), maxLength: 24 });
    fc.assert(
      fc.property(word, word, word, (user, host, rest) => {
        const value = `ssh://${user}@${host}${rest}`;
        let h;
        try {
          h = parseHost(value, { platform: "linux" });
        } catch (err) {
          expect(err).toBeInstanceOf(HostError);
          return;
        }
        expect(h.kind).toBe("ssh");
        expect(h.user.startsWith("-")).toBe(false);
        expect(h.hostname.startsWith("-")).toBe(false);
        expect(h.hostname).not.toBe("");
        expect(h.socket === "" || h.socket.startsWith("/")).toBe(true);
        expect(h.socket).toMatch(/^[A-Za-z0-9._/+,:=@-]*$/);
        const args = dialStdioArgs(h);
        const dash = args.indexOf("--");
        expect(dash).toBeGreaterThan(0);
        expect(args[dash + 1].startsWith("-")).toBe(false);
        // The normal form reads back to the same host.
        expect(parseHost(formatHost(h), { platform: "linux" })).toEqual(h);
      }),
      { numRuns: 500 },
    );
  });
});

describe("isRemoteHost", () => {
  it("tells ssh and tcp from local hosts", () => {
    expect(isRemoteHost("ssh://server")).toBe(true);
    expect(isRemoteHost(" tcp://server:1 ")).toBe(true);
    expect(isRemoteHost("unix:///run/x.sock")).toBe(false);
    expect(isRemoteHost("")).toBe(false);
    expect(isRemoteHost("npipe:////./pipe/x")).toBe(false);
  });
});

describe("sshArgs", () => {
  it("puts the options before the host and the command after it", () => {
    const h = parseHost("ssh://me@server:2222", { platform: "linux" });
    expect(sshArgs(h, "sandpit", "version")).toEqual([
      "-o",
      "BatchMode=yes",
      "-p",
      "2222",
      "--",
      "me@server",
      "sandpit",
      "version",
    ]);
    expect(() => sshArgs(parseHost("tcp://server:1", { platform: "linux" }))).toThrow(/not an ssh/);
  });

  it("refuses remote words that a shell can change", () => {
    expect(sshCommandArgs("ssh://server", "sandpit", "ls", "--format=json")).toEqual([
      "-o",
      "BatchMode=yes",
      "--",
      "server",
      "sandpit",
      "ls",
      "--format=json",
    ]);
    expect(() => sshCommandArgs("ssh://server")).toThrow(/program name/);
    expect(() => sshCommandArgs("ssh://server", "-oProxyCommand=x")).toThrow(/program name/);
    expect(() => sshCommandArgs("ssh://server", "sandpit", "a b")).toThrow(/shell/);
    expect(() => sshCommandArgs("ssh://server", "sandpit", "$(id)")).toThrow(/shell/);
    expect(() => sshCommandArgs("ssh://server", "sandpit", "")).toThrow(/shell/);
    expect(() => sshCommandArgs("tcp://server:1", "sandpit")).toThrow(/not an ssh/);
  });
});
