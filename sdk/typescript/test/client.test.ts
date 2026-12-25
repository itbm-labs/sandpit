// Tests of the client against the fake daemon on a Unix socket.

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { inspect } from "node:util";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  Code,
  HostError,
  Reason,
  RequestError,
  Sandpit,
  SandpitError,
  isConflict,
  isNotFound,
  type Operation,
} from "../src/index.js";
import { startFake, type Fake } from "./fake.js";
import { json, startServer, type TestServer } from "./server.js";

// An OCSF record, with the fields that the tests read.
interface OCSFRecord {
  class_uid: number;
  metadata: { sequence?: number; log_name?: string };
}

// readRecords reads n OCSF records (lines that are not empty) from a
// stream of JSON lines, then cancels the stream.
async function readRecords(stream: ReadableStream<Uint8Array>, n: number): Promise<OCSFRecord[]> {
  const reader = stream.getReader();
  const dec = new TextDecoder();
  const recs: OCSFRecord[] = [];
  let buf = "";
  try {
    while (recs.length < n) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }
      buf += dec.decode(value, { stream: true });
      let i: number;
      while ((i = buf.indexOf("\n")) >= 0 && recs.length < n) {
        const line = buf.slice(0, i).trim();
        buf = buf.slice(i + 1);
        if (line !== "") {
          recs.push(JSON.parse(line) as OCSFRecord);
        }
      }
    }
  } finally {
    await reader.cancel().catch(() => undefined);
  }
  return recs;
}

// tarFile returns a tar stream with one regular file.
function tarFile(name: string, text: string): Uint8Array {
  const data = Buffer.from(text, "utf8");
  const header = Buffer.alloc(512);
  header.write(name, 0, "utf8");
  header.write("0000644\0", 100, "ascii");
  header.write("0000000\0", 108, "ascii");
  header.write("0000000\0", 116, "ascii");
  header.write(data.length.toString(8).padStart(11, "0") + "\0", 124, "ascii");
  header.write("00000000000\0", 136, "ascii");
  header.write("        ", 148, "ascii");
  header.write("0", 156, "ascii");
  header.write("ustar\0" + "00", 257, "ascii");
  let sum = 0;
  for (const b of header) {
    sum += b;
  }
  header.write(sum.toString(8).padStart(6, "0") + "\0 ", 148, "ascii");
  const pad = Buffer.alloc((512 - (data.length % 512)) % 512);
  return Buffer.concat([header, data, pad, Buffer.alloc(1024)]);
}

describe("client on a Unix socket", () => {
  let fake: Fake;
  let sp: Sandpit;

  beforeAll(async () => {
    fake = await startFake("--op-polls", "3", "--approval");
    sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST, pollInterval: { first: 5, longest: 20 } });
  });

  afterAll(async () => {
    await sp?.close();
    await fake?.stop();
  });

  it("knows the host", () => {
    expect(fake.env.SANDPIT_HOST).toBe(`unix://${fake.env.SANDPIT_SDK_FAKE_SOCKET}`);
    expect(sp.host).toBe(fake.env.SANDPIT_HOST);
    expect(sp.socket).toBe(fake.env.SANDPIT_SDK_FAKE_SOCKET);
    expect(sp.baseUrl).toBe("http://sandpitd");
    expect(sp.remote).toBe(false);
  });

  it("reads the system information and the health", async () => {
    const info = await sp.systemInfo();
    expect(info.version).toBeTruthy();
    const h = await sp.health();
    expect(h.status).toBeTruthy();
    const df = await sp.diskUsage();
    expect(df).toBeTypeOf("object");
  });

  it("lists and gets the fixture sandboxes", async () => {
    const list = await sp.listSandboxes();
    const names = list.map((s) => s.name).sort();
    expect(names).toEqual(expect.arrayContaining(["sdk-claude", "sdk-codex", "sdk-shell"]));
    const claude = await sp.getSandbox("sdk-claude");
    expect(claude.id).toBe("5d6b0c000001");
    expect(claude.state).toBe("running");
    const byID = await sp.getSandbox("5d6b0c000002");
    expect(byID.name).toBe("sdk-codex");
    expect(byID.mode).toBe("review");
    const shell = await sp.getSandbox("sdk-shell");
    expect(shell.state).toBe("error");
    const ports = await sp.listPorts("sdk-claude");
    expect(ports.map((p) => p.guest_port)).toContain(3000);
  });

  it("gives a not_found error for an unknown sandbox", async () => {
    const err = await sp.getSandbox("no-such-sandbox").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    const e = err as SandpitError;
    expect(e.status).toBe(404);
    expect(e.code).toBe(Code.NotFound);
    expect(isNotFound(e)).toBe(true);
    expect(isConflict(e)).toBe(false);
  });

  it("creates a sandbox and waits for the operation", async () => {
    const op = await sp.createSandbox({ name: "sdk-new", agent: "shell", mode: "mountless" });
    expect(op.kind).toBe("sandbox.create");
    const seen: Operation[] = [];
    const done = await sp.wait(op.id, { onProgress: (o) => seen.push(o) });
    expect(done.state).toBe("succeeded");
    expect(done.sandbox?.name).toBe("sdk-new");
    expect(seen.length).toBeGreaterThan(0);
    expect(seen[0].id).toBe(op.id);
    const got = await sp.getSandbox("sdk-new");
    expect(got.name).toBe("sdk-new");
    const rm = await sp.removeSandbox("sdk-new", { force: true });
    await sp.wait(rm.id);
    expect(isNotFound(await sp.getSandbox("sdk-new").catch((e: unknown) => e))).toBe(true);
  });

  it("starts and stops a sandbox", async () => {
    const start = await sp.startSandbox("sdk-codex");
    await sp.wait(start.id);
    expect((await sp.getSandbox("sdk-codex")).state).toBe("running");
    const stop = await sp.stopSandbox("sdk-codex", { timeout: 5 });
    await sp.wait(stop.id);
    expect((await sp.getSandbox("sdk-codex")).state).toBe("stopped");
  });

  it("makes, compares and restores a checkpoint, and forks from it", async () => {
    const made = await sp.wait((await sp.createCheckpoint("sdk-codex", { name: "good" })).id);
    expect(made.kind).toBe("checkpoint.create");
    const id = made.checkpoint?.id ?? "";
    expect((await sp.getCheckpoint("sdk-codex", "latest")).id).toBe(id);
    const diff = await sp.diffCheckpoint("sdk-codex", "good");
    expect([diff.from, diff.to]).toEqual([id, "current"]);
    const restored = await sp.wait((await sp.restoreCheckpoint("sdk-codex", "good", { parts: ["disk"] })).id);
    expect(restored.checkpoint?.reason).toBe("restore");
    expect((await sp.listCheckpoints("sdk-codex")).map((c) => c.reason)).toEqual(["manual", "restore"]);
    const fork = await sp.wait((await sp.forkSandbox("sdk-codex", { name: "sdk-fork", checkpoint: "good" })).id);
    expect(fork.sandbox?.forked_from).toMatchObject({ name: "sdk-codex", checkpoint: id });
    await sp.wait((await sp.removeSandbox("sdk-fork", { force: true })).id);
    expect((await sp.removeCheckpoint("sdk-codex", "good")).id).toBe(id);
    const gone = await sp.getCheckpoint("sdk-codex", "good").catch((e: unknown) => e);
    expect(isNotFound(gone)).toBe(true);
  });

  it("changes the settings of a sandbox that runs and restarts it", async () => {
    const got = await sp.updateSandbox("sdk-claude", { resources: { cpus: 3 }, restart_policy: "unless-stopped" });
    expect(got.restart_policy).toBe("unless-stopped");
    expect(got.resources.cpus).toBe(2);
    expect(got.pending?.resources?.cpus).toBe(3);
    const op = await sp.restartSandbox("sdk-claude", { timeout: 5 });
    expect(op.kind).toBe("sandbox.restart");
    expect((await sp.wait(op.id)).sandbox?.resources.cpus).toBe(3);
    expect((await sp.getSandbox("sdk-claude")).pending).toBeUndefined();
  });

  it("reads the logs of a sandbox", async () => {
    const all: string[] = [];
    for await (const e of await sp.sandboxLogs("sdk-claude")) {
      all.push(`${e.source}: ${e.message}`);
    }
    expect(all).toEqual(['helper: level=INFO msg="the sandbox runs"', "agent: Welcome back.", "agent: All tests pass."]);
    const last: string[] = [];
    for await (const e of await sp.sandboxLogs("sdk-claude", { source: "agent", tail: 1, follow: true })) {
      last.push(e.message);
    }
    expect(last).toEqual(["All tests pass."]);
    expect(isNotFound(await sp.sandboxLogs("no-such-sandbox").catch((e: unknown) => e))).toBe(true);
  });

  it("prunes the templates", async () => {
    const res = await sp.pruneTemplates({ dryRun: true });
    expect(res.templates).toEqual([]);
    expect(res.freed_bytes).toBeGreaterThanOrEqual(0);
  });

  it("makes a command session", async () => {
    const ex = await sp.createExec("sdk-claude", { cmd: ["echo", "hi"] });
    expect(ex.id).toBeTruthy();
    const got = await sp.getExec(ex.id);
    expect(got.id).toBe(ex.id);
  });

  it("runs an agent with a conversation or a prompt", async () => {
    expect((await sp.systemInfo()).features).toContain("agent-run");
    await sp.wait((await sp.startSandbox("sdk-codex", { startAgent: false })).id);
    const session = await sp.createExec("sdk-codex", { agent: true, resume: true, tty: true });
    expect(session.started).toBe(true);
    const err = await sp.createExec("sdk-codex", { agent: true, agent_args: ["--model", "x"] }).catch((e: unknown) => e);
    expect((err as SandpitError).reason).toBe(Reason.AgentRunning);
    const task = await sp.createExec("sdk-codex", { agent: true, prompt: "fix the failing test" });
    expect(task.id).not.toBe(session.id);
    expect(task.tty).toBe(false);
    await sp.wait((await sp.stopSandbox("sdk-codex", { timeout: 5 })).id);
  });

  it("reads the templates, the rules, the log and the secrets", async () => {
    const refs = (await sp.listTemplates()).map((t) => t.ref);
    expect(refs).toEqual(
      expect.arrayContaining([
        "ghcr.io/itbm-labs/sandpit/claude-code:1",
        "ghcr.io/itbm-labs/sandpit/codex:1",
        "ghcr.io/itbm-labs/sandpit/base:1",
      ]),
    );
    const rules = (await sp.listPolicyRules()).map((r) => r.id);
    expect(rules).toEqual(expect.arrayContaining(["r-user-1", "r-user-2"]));
    const sbRules = (await sp.listPolicyRules({ sandbox: "sdk-claude" })).map((r) => r.id);
    expect(sbRules).toContain("r-sb-1");
    const log = await sp.policyLog({ sandbox: "sdk-claude" });
    expect(log.length).toBeGreaterThan(0);
    const secrets = (await sp.listSecrets()).map((s) => `${s.scope}/${s.name}`);
    expect(secrets).toEqual(expect.arrayContaining(["user/anthropic", "user/github"]));
    const policy = await sp.getPolicy();
    expect(policy).toBeTypeOf("object");
  });

  it("adds and removes a rule", async () => {
    const r = await sp.createPolicyRule({ decision: "allow", kind: "network", hosts: ["example.org"] });
    expect(r.hosts).toEqual(["example.org"]);
    await sp.deletePolicyRules({ id: r.id });
    const ids = (await sp.listPolicyRules()).map((x) => x.id);
    expect(ids).not.toContain(r.id);
  });

  it("sets and removes a secret, and the value is never in an error", async () => {
    const value = "sk-test-value-0123456789";
    const s = await sp.putSecret("global", "anthropic", value);
    expect(s.name).toBe("anthropic");
    expect(JSON.stringify(s)).not.toContain(value);
    await sp.deleteSecret("global", "anthropic");
    const err = await sp.putSecret("global", "no-such-service-x", value).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect(String((err as Error).message)).not.toContain(value);
  });

  it("exports a stopped sandbox and imports the bundle", async () => {
    const workspace = mkdtempSync(join(tmpdir(), "sdk-move-"));
    const workspace2 = mkdtempSync(join(tmpdir(), "sdk-move-"));
    try {
      const manifest = await sp.exportManifest("sdk-codex");
      const plan = await sp.checkImport({ manifest, name: "sdk-moved", workspace });
      expect(plan.problems ?? []).toEqual([]);
      const bundle = new Uint8Array(await new Response(await sp.exportSandbox("sdk-codex")).arrayBuffer());
      expect(bundle.byteLength).toBeGreaterThan(1024);
      const op = await sp.importSandbox(bundle, { name: "sdk-moved", workspace });
      expect(op.kind).toBe("sandbox.import");
      const done = await sp.wait(op.id);
      expect(done.state).toBe("succeeded");
      expect((await sp.getSandbox("sdk-moved")).workspace).toBe(workspace);
      // The stream of an export goes straight into an import.
      const piped = await sp.importSandbox(await sp.exportSandbox("sdk-codex"), { name: "sdk-moved-2", workspace: workspace2 });
      expect((await sp.wait(piped.id)).state).toBe("succeeded");
    } finally {
      rmSync(workspace, { recursive: true, force: true });
      rmSync(workspace2, { recursive: true, force: true });
    }
    const err = await sp.exportSandbox("sdk-claude").catch((e: unknown) => e);
    expect(isConflict(err)).toBe(true);
  });

  it("imports a template from a Docker archive", async () => {
    const manifest = JSON.stringify([{ Config: "c.json", RepoTags: ["sdk-imported:1"], Layers: [] }]);
    const op = await sp.importTemplate(tarFile("manifest.json", manifest), { format: "docker-archive" });
    expect(op.kind).toBe("template.import");
    expect((await sp.wait(op.id)).state).toBe("succeeded");
    expect((await sp.listTemplates()).map((t) => t.ref)).toContain("docker.io/library/sdk-imported:1");
    const err = await sp.importTemplate(new Uint8Array(1024), { format: "docker-archive" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).code).toBe(Code.Invalid);
  });

  it("reads the network log as OCSF records", async () => {
    const text = await new Response(await sp.policyLogOCSF({ sandbox: "sdk-claude", limit: 2 })).text();
    const lines = text.split("\n").filter((l) => l !== "");
    expect(lines.length).toBeGreaterThan(0);
    expect(lines.length).toBeLessThanOrEqual(2);
    for (const l of lines) {
      expect(JSON.parse(l)).toHaveProperty("class_uid");
    }
  });

  it("adds, reads and removes an agent file", async () => {
    const definition = "version: 1\nname: sdk-agent\nimage: acme/agent:1\ncommand: [agent]\npermission_flags: [--yes]\n";
    const agent = await sp.addAgent({ definition, origin: "a test" });
    expect(agent).toMatchObject({ name: "sdk-agent", source: "user", command: ["agent", "--yes"] });
    expect((await sp.agent("sdk-agent")).definition).toBe(definition);
    const names = (await sp.listAgents()).map((a) => a.name);
    expect(names).toEqual(expect.arrayContaining(["claude", "shell", "sdk-agent"]));
    expect(isConflict(await sp.addAgent({ definition }).catch((e: unknown) => e))).toBe(true);
    const bad = await sp.addAgent({ definition: "version: 1\nname: sdk-agent\ncomand: [x]\n", replace: true }).catch((e: unknown) => e);
    expect((bad as SandpitError).code).toBe(Code.Invalid);
    expect((bad as SandpitError).message).toContain("3:1");
    await sp.removeAgent("sdk-agent");
    expect((await sp.agent("sdk-agent").catch((e: unknown) => e)) as SandpitError).toMatchObject({ code: Code.NotFound });
  });

  it("checks a model server", async () => {
    const all = await sp.checkModel({ agent: "claude", model: { provider: "ollama" }, list_only: true });
    expect(all.models?.map((m) => m.name)).toEqual(["coder:30b", "tiny:latest"]);
    const one = await sp.checkModel({ agent: "claude", model: { provider: "ollama", name: "coder:30b" } });
    expect(one.model).toMatchObject({ base_url: "http://localhost:11434", context_window: 65536 });
    const bad = await sp.checkModel({ agent: "claude", model: { provider: "vllm", name: "coder" } }).catch((e: unknown) => e);
    expect((bad as SandpitError).message).toContain("does not answer");
  });

  it("lists and updates the agents", async () => {
    const claude = async (check = false) => (await sp.listAgents({ check })).find((a) => a.name === "claude");
    const before = await claude();
    expect(before?.version_setting).toBe("pinned");
    expect(before?.version).toBe(before?.pinned_version);
    const op = await sp.wait((await sp.updateAgent("claude", { version: "9.8.7" })).id);
    expect(op.kind).toBe("agent.update");
    expect(await claude(true)).toMatchObject({ version: "9.8.7", version_setting: "9.8.7", template_ready: true });
    // With no version, the request asks for the newest version.
    await sp.wait((await sp.updateAgent("codex")).id);
    await expect(sp.updateAgent("shell")).rejects.toMatchObject({ code: "invalid_argument" });
  });

  it("lists and answers an approval", async () => {
    const list = await sp.listApprovals();
    expect(list.map((a) => a.id)).toContain("ap-sdk-1");
    const a = await sp.answerApproval("ap-sdk-1", { decision: "deny", scope: "once" });
    expect(a.id).toBe("ap-sdk-1");
  });

  it("cancels a waiting call with an AbortSignal", async () => {
    const op = await sp.pullTemplate("ghcr.io/itbm-labs/sandpit/base:1");
    const ac = new AbortController();
    ac.abort(new Error("stop now"));
    await expect(sp.wait(op.id, { signal: ac.signal })).rejects.toThrow("stop now");
  });

  it("calls the API client of openapi-fetch", async () => {
    const r = await sp.api.GET("/v1/sandboxes/{id}", { params: { path: { id: "sdk-claude" } } });
    expect(r.response.status).toBe(200);
    expect(r.data?.name).toBe("sdk-claude");
    const missing = await sp.api.GET("/v1/sandboxes/{id}", { params: { path: { id: "nope" } } });
    expect(missing.response.status).toBe(404);
    expect(missing.error?.code).toBe("not_found");
  });

  it("sends a raw request", async () => {
    const res = await sp.fetch("/v1/system/health");
    expect(res.status).toBe(200);
    expect(await res.json()).toHaveProperty("status");
    await expect(sp.fetch("//evil.example/x")).rejects.toThrow(TypeError);
    await expect(sp.fetch("v1/system/health")).rejects.toThrow(TypeError);
  });

  it("shows no token", () => {
    const c = Sandpit.connect({ host: fake.env.SANDPIT_HOST, token: "sandpit_secretvalue" });
    expect(inspect(c)).not.toContain("secretvalue");
    expect(JSON.stringify(c)).not.toContain("secretvalue");
    expect(String(c)).not.toContain("secretvalue");
    void c.close();
  });
});

describe("OCSF events of the fake daemon", () => {
  let fake: Fake;

  beforeAll(async () => {
    fake = await startFake("--events", "50ms");
  });

  afterAll(async () => {
    await fake?.stop();
  });

  it("reads the events as OCSF records and continues after a sequence number", async () => {
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    try {
      const recs = await readRecords(await sp.ocsfEvents({ types: ["network.decision"], sandbox: "sdk-claude" }), 3);
      expect(recs.length).toBe(3);
      for (const r of recs) {
        expect(r.class_uid).toBeTypeOf("number");
        expect(r.metadata.sequence).toBeTypeOf("number");
      }
      const seqs = recs.map((r) => r.metadata.sequence ?? 0);
      expect(seqs[1]).toBeGreaterThan(seqs[0]);
      expect(seqs[2]).toBeGreaterThan(seqs[1]);
      // The daemon sends the records after Last-Event-ID again.
      const again = await readRecords(
        await sp.ocsfEvents({ types: ["network.decision"], sandbox: "sdk-claude", lastEventId: String(seqs[0]) }),
        2,
      );
      expect(again.map((r) => r.metadata.sequence)).toEqual([seqs[1], seqs[2]]);
    } finally {
      await sp.close();
    }
  });

  it("ends an open OCSF event stream at close", async () => {
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    const stream = await sp.ocsfEvents();
    const reader = stream.getReader();
    expect((await reader.read()).done).toBe(false);
    await sp.close();
    let err: unknown;
    for (let i = 0; i < 1000 && err === undefined; i++) {
      await reader.read().then(
        (r) => {
          if (r.done) {
            err = new Error("the stream ended with no error");
          }
        },
        (e: unknown) => (err = e),
      );
    }
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("the client is closed");
    await expect(sp.ocsfEvents()).rejects.toThrow();
  });

  it("stops the OCSF event stream with the signal", async () => {
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    try {
      const ac = new AbortController();
      const reader = (await sp.ocsfEvents({ signal: ac.signal })).getReader();
      expect((await reader.read()).done).toBe(false);
      ac.abort(new Error("stop now"));
      let err: unknown;
      for (let i = 0; i < 1000 && err === undefined; i++) {
        await reader.read().catch((e: unknown) => (err = e));
      }
      expect((err as Error).message).toBe("stop now");
    } finally {
      await sp.close();
    }
  });
});

describe("OCSF event requests", () => {
  let srv: TestServer;
  let sp: Sandpit;

  beforeAll(async () => {
    srv = await startServer();
    sp = Sandpit.connect({ host: srv.host });
  });

  afterAll(async () => {
    await sp?.close();
    await srv?.close();
  });

  it("asks for the OCSF format and JSON lines, with the filter and Last-Event-ID", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(200, { "content-type": "application/x-ndjson; charset=utf-8" });
      res.end('{"class_uid":4001,"metadata":{"sequence":8}}\n\n{"class_uid":2004,"metadata":{"sequence":9}}\n');
    };
    const before = srv.requests.length;
    const recs = await readRecords(await sp.ocsfEvents({ types: ["network.decision", "alert"], sandbox: "sb 1", lastEventId: "7" }), 5);
    expect(recs.map((r) => r.metadata.sequence)).toEqual([8, 9]);
    const req = srv.requests[before];
    expect(req.method).toBe("GET");
    expect(req.url).toBe("/v1/events?format=ocsf&types=network.decision%2Calert&sandbox=sb+1");
    expect(req.headers.accept).toBe("application/x-ndjson");
    expect(req.headers["last-event-id"]).toBe("7");
    await readRecords(await sp.ocsfEvents(), 1);
    expect(srv.requests[before + 1].url).toBe("/v1/events?format=ocsf");
    expect(srv.requests[before + 1].headers["last-event-id"]).toBeUndefined();
  });

  it("refuses an answer that is not JSON lines", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.end("id: 1\nevent: alert\ndata: {}\n\n");
    };
    const err = await sp.ocsfEvents().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe('the daemon did not send OCSF records: the answer has the type "text/event-stream"');
  });

  it("gives the error of the daemon", async () => {
    srv.handler = (_req, res) => json(res, 400, { code: "invalid_argument", message: "Last-Event-ID must be a sequence number" });
    const err = await sp.ocsfEvents({ lastEventId: "x" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).status).toBe(400);
    expect((err as SandpitError).code).toBe(Code.Invalid);
  });
});

describe("connect", () => {
  it("refuses a host with an unknown scheme", () => {
    expect(() => Sandpit.connect({ host: "http://server" })).toThrow(HostError);
  });

  it("accepts an ssh:// host and starts no ssh until the first request", async () => {
    const c = Sandpit.connect({ host: "ssh://me@server", sshCommand: "/nonexistent/ssh" });
    await c.close();
  });

  it("refuses an ssh:// host with a user that can be an ssh option", () => {
    expect(() => Sandpit.connect({ host: "ssh://-oProxyCommand=x@server" })).toThrow(HostError);
  });

  it("refuses a tcp:// host with no client certificate", () => {
    expect(() => Sandpit.connect({ host: "tcp://127.0.0.1:7443" })).toThrow(/client certificate/);
  });

  it("refuses both TLS options", () => {
    expect(() => Sandpit.connect({ host: "tcp://127.0.0.1:7443", tlsBundle: "/x", tls: { cert: "", key: "" } })).toThrow(
      TypeError,
    );
  });

  it("refuses a token with a character that is not allowed, with no value in the error", () => {
    let msg = "";
    try {
      Sandpit.connect({ host: "unix:///tmp/none.sock", token: "sandpit_bad value" });
    } catch (err) {
      msg = (err as Error).message;
    }
    expect(msg).toMatch(/not allowed/);
    expect(msg).not.toContain("bad value");
    expect(() => Sandpit.connect({ host: "unix:///tmp/none.sock", token: "x".repeat(513) })).toThrow(/too long/);
  });

  it("reads the variables in fromEnv", () => {
    const c = Sandpit.fromEnv({}, { SANDPIT_HOST: "unix:///tmp/sandpit-test/x.sock", SANDPIT_TOKEN: "  sandpit_x  " });
    expect(c.host).toBe("unix:///tmp/sandpit-test/x.sock");
    void c.close();
    const d = Sandpit.fromEnv({ host: "/tmp/sandpit-test/y.sock" }, { SANDPIT_HOST: "http://bad" });
    expect(d.socket).toBe("/tmp/sandpit-test/y.sock");
    void d.close();
  });
});
