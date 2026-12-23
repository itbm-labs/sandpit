// Tests of the ssh:// transport with a fake ssh program: a shell script
// that runs bin/sandpit-sdk-fake in its ssh mode. The fake checks the
// arguments, and joins its stdin and its stdout to the socket of a fake
// daemon, as "sandpit system dial-stdio" does on a server.

import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import fc from "fast-check";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  DEFAULT_SSH_COMMAND,
  HostError,
  MAX_SSH_CONNECTIONS,
  SSHError,
  Sandpit,
  UnreachableError,
  checkSSHCommand,
  isUnauthenticated,
  isUnreachable,
  type Event,
} from "../src/index.js";
import { fakePath, startFake, type Fake } from "./fake.js";

// quote quotes s for a POSIX shell.
function quote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

// fakeSSH writes a fake ssh program to dir/name. The program sets the
// variables of env, then runs the fake in its ssh mode. When live is set,
// the program keeps a file in the live directory while it runs.
function fakeSSH(dir: string, name: string, env: Record<string, string> = {}, live?: string): string {
  const path = join(dir, name);
  const lines = ["#!/bin/sh"];
  for (const [k, v] of Object.entries(env)) {
    lines.push(`${k}=${quote(v)}`, `export ${k}`);
  }
  if (live) {
    lines.push(`touch ${quote(live)}/$$`, `${quote(fakePath())} ssh "$@"`, "code=$?", `rm -f ${quote(live)}/$$`, "exit $code");
  } else {
    lines.push(`exec ${quote(fakePath())} ssh "$@"`);
  }
  writeFileSync(path, lines.join("\n") + "\n", { mode: 0o755 });
  return path;
}

// logged returns the argument lists in the log of the fake ssh.
function logged(path: string): string[][] {
  if (!existsSync(path)) {
    return [];
  }
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((l) => l !== "")
    .map((l) => JSON.parse(l) as string[]);
}

// unreachable returns the SSHError of an UnreachableError.
function sshErrorOf(err: unknown): SSHError {
  expect(err).toBeInstanceOf(UnreachableError);
  const cause = (err as UnreachableError).cause;
  expect(cause).toBeInstanceOf(SSHError);
  return cause as SSHError;
}

describe.skipIf(process.platform === "win32")("ssh:// transport", () => {
  let fake: Fake;
  let dir: string;
  let socket: string;

  beforeAll(async () => {
    fake = await startFake("--events", "50ms");
    socket = fake.env.SANDPIT_SDK_FAKE_SOCKET;
    dir = mkdtempSync(join(tmpdir(), "sdk-ssh-"));
  });

  afterAll(async () => {
    await fake?.stop();
    if (dir) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("runs ssh with the dial-stdio arguments and no shell", async () => {
    const log = join(dir, "args.log");
    const ssh = fakeSSH(dir, "ssh-args", { SANDPIT_SDK_FAKE_SSH_LOG: log });
    const sp = Sandpit.connect({ host: `ssh://me@server.example:2222${socket}`, sshCommand: ssh });
    expect(sp.remote).toBe(true);
    expect(sp.socket).toBe("");
    expect(sp.baseUrl).toBe("http://sandpitd");
    const info = await sp.systemInfo();
    expect(info.version).toBeTruthy();
    expect((await sp.listSandboxes()).length).toBeGreaterThan(0);
    await sp.close();
    const runs = logged(log);
    expect(runs.length).toBeGreaterThanOrEqual(1);
    for (const args of runs) {
      expect(args).toEqual([
        "-o",
        "BatchMode=yes",
        "-p",
        "2222",
        "--",
        "me@server.example",
        "sandpit",
        "system",
        "dial-stdio",
        "--socket",
        socket,
      ]);
    }
  });

  it("reads SANDPIT_SSH_COMMAND in fromEnv", async () => {
    const ssh = fakeSSH(dir, "ssh-env", { SANDPIT_SDK_FAKE_SOCKET: socket });
    const sp = Sandpit.fromEnv({}, { SANDPIT_HOST: "ssh://server", SANDPIT_SSH_COMMAND: ssh });
    expect((await sp.health()).status).toBeTruthy();
    await sp.close();
    expect(DEFAULT_SSH_COMMAND).toBe("ssh");
  });

  it("carries events, attach, SSH and files over ssh", async () => {
    const ssh = fakeSSH(dir, "ssh-streams", { SANDPIT_SDK_FAKE_SOCKET: socket });
    const sp = Sandpit.connect({ host: "ssh://me@server", sshCommand: ssh });
    try {
      const stream = await sp.events({ types: ["network.decision"] });
      const got: Event[] = [];
      for await (const ev of stream) {
        got.push(ev);
        if (got.length === 2) {
          break;
        }
      }
      expect(got[0].type).toBe("network.decision");

      const x = await sp.createExec("sdk-claude", { cmd: ["echo", "over", "ssh"] });
      const parts: Buffer[] = [];
      const s = await sp.attach(x.id, { stdout: (b) => void parts.push(Buffer.from(b)) });
      expect(await s.wait()).toBe(0);
      expect(Buffer.concat(parts).toString()).toBe("over ssh\n");

      const conn = await sp.dialSSH("sdk-claude");
      const echoed = new Promise<string>((resolve) => conn.once("data", (b: Buffer) => resolve(b.toString())));
      conn.write("SSH-2.0-ping\r\n");
      expect(await echoed).toBe("SSH-2.0-ping\r\n");
      conn.destroy();

      const tar = sp.copyFrom("sdk-claude", "/home/sdk/hello.txt");
      const body = Buffer.from(await new Response(await tar).arrayBuffer());
      expect(body.toString("latin1")).toContain("hello from the SDK fake\n");
    } finally {
      await sp.close();
    }
  });

  it("ends the event streams at close and keeps an attach session open over ssh", async () => {
    const ssh = fakeSSH(dir, "ssh-close", { SANDPIT_SDK_FAKE_SOCKET: socket });
    const sp = Sandpit.connect({ host: "ssh://me@server", sshCommand: ssh });
    const stream = await sp.events();
    expect((await stream.next()).done).toBe(false);
    const x = await sp.createExec("sdk-claude", { cmd: ["cat"], stdin: true });
    const parts: Buffer[] = [];
    const cat = await sp.attach(x.id, { stdout: (b) => void parts.push(Buffer.from(b)) });
    await sp.close();
    let err: unknown;
    for (let i = 0; i < 100 && err === undefined; i++) {
      await stream.next().catch((e: unknown) => (err = e));
    }
    expect((err as Error).message).toBe("the client is closed");
    await cat.write("after close\n");
    await cat.closeStdin();
    expect(await cat.wait()).toBe(0);
    expect(Buffer.concat(parts).toString()).toBe("after close\n");
  });

  it("sends the token over ssh", async () => {
    const secured = await startFake("--require-token");
    try {
      const ssh = fakeSSH(dir, "ssh-token", { SANDPIT_SDK_FAKE_SOCKET: secured.env.SANDPIT_SDK_FAKE_SOCKET });
      const none = Sandpit.connect({ host: "ssh://server", sshCommand: ssh });
      expect(isUnauthenticated(await none.health().catch((e: unknown) => e))).toBe(true);
      await none.close();
      const sp = Sandpit.connect({ host: "ssh://server", sshCommand: ssh, token: secured.token });
      expect((await sp.systemInfo()).client?.transport).toBeTruthy();
      const x = await sp.createExec("sdk-claude", { cmd: ["exit", "3"] });
      const s = await sp.attach(x.id);
      expect(await s.wait()).toBe(3);
      await sp.close();
    } finally {
      await secured.stop();
    }
  });

  const failures: Array<[string, number, RegExp, RegExp]> = [
    ["hostkey", 255, /Host key verification failed/, /accept its host key/],
    ["denied", 255, /Permission denied/, /ssh-add/],
    ["resolve", 255, /Could not resolve hostname/, /host name/],
    ["notfound", 127, /command not found/, /Install Sandpit on the server/],
    ["nodaemon", 1, /cannot connect to the Sandpit daemon on this server/, /^$/],
  ];
  for (const [mode, code, text, hint] of failures) {
    it(`gives an SSHError when ssh fails (${mode})`, async () => {
      const ssh = fakeSSH(dir, `ssh-${mode}`, { SANDPIT_SDK_FAKE_SSH_MODE: mode, SANDPIT_SDK_FAKE_SOCKET: socket });
      const sp = Sandpit.connect({ host: "ssh://me@server.example", sshCommand: ssh });
      const err = await sp.health().catch((e: unknown) => e);
      await sp.close();
      expect(isUnreachable(err)).toBe(true);
      expect((err as UnreachableError).socket).toBe("ssh://me@server.example");
      const e = sshErrorOf(err);
      expect(e.exitCode).toBe(code);
      expect(e.message).toMatch(text);
      expect(e.message).toMatch(new RegExp(`^ssh exited with code ${code}: `));
      expect(e.message).not.toContain("\r");
      expect(e.message).not.toContain("\u001b");
      expect(e.hint).toMatch(hint);
      expect((err as Error).message).toMatch(/^cannot connect to the Sandpit daemon at ssh:\/\/me@server\.example: ssh exited/);
    });
  }

  it("gives an SSHError for a WebSocket when ssh fails", async () => {
    const ssh = fakeSSH(dir, "ssh-ws-denied", { SANDPIT_SDK_FAKE_SSH_MODE: "denied" });
    const sp = Sandpit.connect({ host: "ssh://server", sshCommand: ssh });
    const err = await sp.dialSSH("sdk-claude").catch((e: unknown) => e);
    await sp.close();
    expect(sshErrorOf(err).exitCode).toBe(255);
  });

  it("cleans the stderr of ssh", () => {
    const e = new SSHError(255, "first line\nsecond \x1b[31mred\x1b[0m line\u202e\r\n\r\n");
    expect(e.message).toBe("ssh exited with code 255: second  [31mred [0m line");
    expect(e.stderr).not.toContain("\x1b");
    expect(e.stderr).toContain("\n");
    expect(new SSHError(-1, "").message).toBe("ssh closed the connection");
    expect(new SSHError(-1, "").hint).toBe("");
    expect(new SSHError(255, "x".repeat(1000)).message.length).toBeLessThan(400);
  });

  it("gives an UnreachableError when the ssh program does not start", async () => {
    const sp = Sandpit.connect({ host: "ssh://server", sshCommand: join(dir, "no-such-ssh") });
    const err = await sp.health().catch((e: unknown) => e);
    await sp.close();
    expect(isUnreachable(err)).toBe(true);
    expect((err as Error).message).toMatch(/cannot start the ssh program: .*no-such-ssh.* does not exist/);
  });

  it("refuses an ssh program with a control character or no name", () => {
    expect(() => checkSSHCommand("ssh\n-oProxyCommand=x")).toThrow(/control character/);
    expect(() => checkSSHCommand("")).toThrow(/empty/);
    expect(() => checkSSHCommand("x".repeat(5000))).toThrow(/too long/);
    expect(() => Sandpit.connect({ host: "ssh://server", sshCommand: "ssh\u0000" })).toThrow(TypeError);
    expect(() => checkSSHCommand("/usr/bin/ssh")).not.toThrow();
  });

  it(`runs at most ${MAX_SSH_CONNECTIONS} ssh processes and waits for a free one`, async () => {
    const live = join(dir, "live");
    mkdirSync(live);
    const ssh = fakeSSH(dir, "ssh-limit", { SANDPIT_SDK_FAKE_SOCKET: socket }, live);
    const sp = Sandpit.connect({ host: "ssh://server", sshCommand: ssh });
    // Count the ssh processes that run at the same time.
    let most = 0;
    const counter = setInterval(() => {
      most = Math.max(most, readdirSync(live).length);
    }, 2);
    try {
      const ids: string[] = [];
      for (let i = 0; i < MAX_SSH_CONNECTIONS; i++) {
        ids.push((await sp.createExec("sdk-claude", { cmd: ["cat"], stdin: true })).id);
      }
      // Each attach holds one ssh process.
      const sessions = [];
      for (const id of ids) {
        sessions.push(await sp.attach(id));
      }
      let done = false;
      const health = sp.health().then((h) => {
        done = true;
        return h;
      });
      await new Promise((r) => setTimeout(r, 500));
      expect(done).toBe(false);
      await sessions[0].close();
      expect((await health).status).toBeTruthy();
      for (const s of sessions.slice(1)) {
        await s.close();
      }
      expect(most).toBeGreaterThan(0);
      expect(most).toBeLessThanOrEqual(MAX_SSH_CONNECTIONS);
    } finally {
      clearInterval(counter);
      await sp.close();
    }
  });

  it("closes idle connections when the WebSockets need the ssh processes", async () => {
    const ssh = fakeSSH(dir, "ssh-idle", { SANDPIT_SDK_FAKE_SOCKET: socket });
    const sp = Sandpit.connect({ host: "ssh://server", sshCommand: ssh });
    try {
      // Four requests at the same time make four connections, which then
      // stay idle.
      await Promise.all([sp.health(), sp.health(), sp.health(), sp.health()]);
      const ids: string[] = [];
      for (let i = 0; i < 3; i++) {
        ids.push((await sp.createExec("sdk-claude", { cmd: ["cat"], stdin: true })).id);
      }
      const start = Date.now();
      const sessions = [];
      for (const id of ids) {
        sessions.push(await sp.attach(id));
      }
      expect((await sp.health()).status).toBeTruthy();
      expect(Date.now() - start).toBeLessThan(15_000);
      const parts: Buffer[] = [];
      const last = await sp.attach((await sp.createExec("sdk-claude", { cmd: ["echo", "still", "here"] })).id, {
        stdout: (b) => void parts.push(Buffer.from(b)),
      });
      for (const s of sessions) {
        await s.close();
      }
      expect(await last.wait()).toBe(0);
      expect(Buffer.concat(parts).toString()).toBe("still here\n");
    } finally {
      await sp.close();
    }
  });

  it("starts ssh only for a user and a host that cannot be ssh options", async () => {
    const log = join(dir, "prop.log");
    const ssh = fakeSSH(dir, "ssh-prop", { SANDPIT_SDK_FAKE_SOCKET: socket, SANDPIT_SDK_FAKE_SSH_LOG: log });
    const part = fc.string({ unit: fc.constantFrom(..."ab-._1"), minLength: 1, maxLength: 12 });
    await fc.assert(
      fc.asyncProperty(part, part, fc.integer({ min: 1, max: 65535 }), async (user, host, port) => {
        const before = logged(log).length;
        let sp: Sandpit;
        try {
          sp = Sandpit.connect({ host: `ssh://${user}@${host}:${port}`, sshCommand: ssh });
        } catch (err) {
          expect(err).toBeInstanceOf(HostError);
          expect(user.startsWith("-") || host.startsWith("-") || host.startsWith(".")).toBe(true);
          expect(logged(log).length).toBe(before);
          return;
        }
        expect(user.startsWith("-")).toBe(false);
        expect(host.startsWith("-") || host.startsWith(".")).toBe(false);
        try {
          await sp.health();
        } finally {
          await sp.close();
        }
        const args = logged(log).at(-1)!;
        expect(args).toEqual(["-o", "BatchMode=yes", "-p", String(port), "--", `${user}@${host}`, "sandpit", "system", "dial-stdio"]);
      }),
      { numRuns: 25 },
    );
  });
});
