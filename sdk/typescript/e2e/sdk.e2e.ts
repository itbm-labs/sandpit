// End-to-end tests of the SDK against a real daemon. Run them with
// npm run test:e2e. They use the daemon of SANDPIT_HOST (and
// SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_SSH_COMMAND), and skip
// when SANDPIT_HOST is not set. With SANDPIT_E2E_REQUIRE=1, a missing
// SANDPIT_HOST is a failure. The tests make one mountless sandbox from
// SANDPIT_E2E_TEMPLATE (default alpine:3.22) and remove it at the end.

import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { Sandpit, isNotFound, type EventStream, type Sandbox } from "../src/index.js";
import { tarFiles, tarOf } from "../test/tar.js";

const host = process.env.SANDPIT_HOST ?? "";
const template = process.env.SANDPIT_E2E_TEMPLATE || "alpine:3.22";

// collect returns an output function and the text that it got.
function collect(): { sink: (b: Uint8Array) => void; text: () => string } {
  const parts: Buffer[] = [];
  return { sink: (b) => void parts.push(Buffer.from(b)), text: () => Buffer.concat(parts).toString("utf8") };
}

// readAll reads a web stream to the end.
async function readAll(s: ReadableStream<Uint8Array>): Promise<Buffer> {
  const parts: Uint8Array[] = [];
  for await (const c of s as unknown as AsyncIterable<Uint8Array>) {
    parts.push(c);
  }
  return Buffer.concat(parts);
}

describe("the e2e settings", () => {
  it("has a daemon, or is allowed to skip", () => {
    if (process.env.SANDPIT_E2E_REQUIRE === "1") {
      expect(host, "set SANDPIT_HOST to the daemon of the e2e tests").not.toBe("");
    }
  });
});

describe.skipIf(host === "")("the SDK with a real daemon", () => {
  const name = `sdk-ts-e2e-${process.pid}-${Date.now().toString(36)}`;
  let sp: Sandpit;
  let events: EventStream;
  let ocsf: ReadableStreamDefaultReader<Uint8Array> | undefined;
  let sb: Sandbox | undefined;

  beforeAll(async () => {
    sp = Sandpit.fromEnv();
    await sp.health();
    events = await sp.events({ types: ["sandbox.state"] });
    ocsf = (await sp.ocsfEvents({ types: ["sandbox.state"], sandbox: name })).getReader();
    const op = await sp.createSandbox({ agent: "shell", name, mode: "mountless", template, start: true });
    const done = await sp.wait(op.id);
    sb = done.sandbox ?? (await sp.getSandbox(name));
  });

  afterAll(async () => {
    await events?.close();
    await ocsf?.cancel().catch(() => undefined);
    if (sp) {
      // Remove the sandbox also when its start failed.
      try {
        const op = await sp.removeSandbox(sb?.id ?? name, { force: true });
        await sp.wait(op.id);
      } catch (err) {
        if (!isNotFound(err)) {
          throw err;
        }
      }
      await sp.close();
    }
  });

  it("reads the state event of the new sandbox", async () => {
    const signal = AbortSignal.timeout(60_000);
    for (;;) {
      const r = await Promise.race([
        events.next(),
        new Promise<never>((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true })),
      ]);
      expect(r.done).toBe(false);
      if (r.value?.sandbox === sb!.id || r.value?.sandbox === name) {
        expect(r.value.type).toBe("sandbox.state");
        expect(r.value.seq).toBeGreaterThan(0);
        break;
      }
    }
  });

  it("reads the state event of the new sandbox as an OCSF record", async () => {
    const signal = AbortSignal.timeout(60_000);
    const timeout = new Promise<never>((_, reject) =>
      signal.addEventListener("abort", () => reject(signal.reason), { once: true }),
    );
    const dec = new TextDecoder();
    let buf = "";
    for (;;) {
      const i = buf.indexOf("\n");
      if (i < 0) {
        const r = await Promise.race([ocsf!.read(), timeout]);
        expect(r.done).toBe(false);
        buf += dec.decode(r.value, { stream: true });
        continue;
      }
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (line === "") {
        continue;
      }
      const rec = JSON.parse(line) as { class_uid?: unknown; metadata?: { sequence?: number }; application?: { name?: string } };
      expect(rec.class_uid).toBeTypeOf("number");
      expect(rec.metadata?.sequence).toBeGreaterThan(0);
      expect(rec.application?.name).toBe(name);
      break;
    }
  });

  it("runs a command and gives its output and exit code", async () => {
    const x = await sp.createExec(sb!.id, { cmd: ["sh", "-c", "echo out; echo err >&2; exit 3"] });
    const out = collect();
    const err = collect();
    const s = await sp.attach(x.id, { stdout: out.sink, stderr: err.sink });
    expect(await s.wait()).toBe(3);
    expect(out.text()).toBe("out\n");
    expect(err.text()).toBe("err\n");
  });

  it("sends input to a command", async () => {
    const x = await sp.createExec(sb!.id, { cmd: ["cat"], stdin: true });
    const out = collect();
    const s = await sp.attach(x.id, { stdout: out.sink });
    await s.write("one\ntwo\n");
    await s.closeStdin();
    expect(await s.wait()).toBe(0);
    expect(out.text()).toBe("one\ntwo\n");
  });

  it("copies a file to the sandbox and back", async () => {
    await sp.copyTo(sb!.id, "/tmp", tarOf("sdk-e2e.txt", "hello from the TypeScript SDK\n"));
    const files = tarFiles(await readAll(await sp.copyFrom(sb!.id, "/tmp/sdk-e2e.txt")));
    expect(files.get("sdk-e2e.txt")?.toString()).toBe("hello from the TypeScript SDK\n");
  });

  it("opens an SSH connection to the sandbox", async () => {
    const conn = await sp.dialSSH(sb!.id);
    try {
      // The SSH server sends its version line first.
      const first = await new Promise<Buffer>((resolve, reject) => {
        conn.once("data", (b: Buffer) => resolve(b));
        conn.once("error", reject);
        conn.once("end", () => reject(new Error("the SSH stream ended")));
      });
      expect(first.toString("latin1")).toMatch(/^SSH-2\.0-/);
    } finally {
      conn.destroy();
    }
  });
});
