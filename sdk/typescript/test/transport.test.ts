import { chownSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Agent, setGlobalOrigin } from "undici";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { Sandpit } from "../src/client.js";
import { ForeignDaemonError, RequestError, SandpitError, UnreachableError } from "../src/errors.js";
import { checkSocketOwner, isBrowserHeader, stripBrowserHeaders, withoutBrowserHeaders } from "../src/transport.js";
import { json, startServer, type Handler, type TestServer } from "./server.js";

const uid = process.getuid?.() ?? -1;

const operation = { id: "op-1", kind: "sandbox.create", state: "running", created_at: "2026-01-01T00:00:00Z" };

describe("local transport", () => {
  let srv: TestServer;
  let client: Sandpit | undefined;

  beforeAll(async () => {
    srv = await startServer();
  });

  afterAll(async () => {
    await srv.close();
  });

  afterEach(async () => {
    await client?.close();
    client = undefined;
    srv.requests.length = 0;
    srv.handler = (_req, res) => json(res, 200, {});
  });

  function connect(extra: Parameters<typeof Sandpit.connect>[0] = {}): Sandpit {
    const c = Sandpit.connect({ host: srv.host, token: "sandpit_test", ...extra });
    client = c;
    return c;
  }

  it("tells that the socket does not exist", async () => {
    const dir = mkdtempSync(join(tmpdir(), "sdk-none-"));
    try {
      const err = await connect({ host: `unix://${join(dir, "none.sock")}` })
        .health().catch((e: unknown) => e);
      expect(err).toBeInstanceOf(UnreachableError);
      expect((err as Error).message).toContain("the socket does not exist");
      expect((err as UnreachableError).socket).toBe(join(dir, "none.sock"));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("sends the request again with the same key when the connection breaks", async () => {
    srv.handler = (_req, res, n) => {
      if (n < 3) {
        res.socket?.destroy();
        return;
      }
      json(res, 202, operation);
    };
    const op = await connect().createSandbox({ agent: "shell" });
    expect(op.id).toBe("op-1");
    expect(srv.requests).toHaveLength(3);
    const keys = srv.requests.map((r) => r.headers["idempotency-key"]);
    expect(keys[0]).toMatch(/^[0-9a-f]{32}$/);
    expect(new Set(keys).size).toBe(1);
  });

  it("stops after three attempts", async () => {
    srv.handler = (_req, res) => res.socket?.destroy();
    const err = await connect().createSandbox({ agent: "shell" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toMatch(/^request to the Sandpit daemon failed: /);
    expect(srv.requests).toHaveLength(3);
  });

  it("does not send a request with no key again", async () => {
    srv.handler = (_req, res) => res.socket?.destroy();
    const err = await connect().getSandbox("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect(srv.requests).toHaveLength(1);
  });

  it("does not send a request again after an error answer", async () => {
    srv.handler = (_req, res) => json(res, 409, { code: "conflict", message: "name in use" });
    const err = await connect().createSandbox({ agent: "shell" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).code).toBe("conflict");
    expect(srv.requests).toHaveLength(1);
  });

  it("reads at most 64 KiB of an error answer", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(500, { "content-type": "application/json" });
      res.end(JSON.stringify({ code: "internal", message: "y".repeat(200_000) }));
    };
    const err = await connect().getSandbox("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).status).toBe(500);
    // The JSON body is cut, so the SDK uses the first 200 bytes of its text.
    expect(Buffer.byteLength((err as SandpitError).apiMessage)).toBeLessThan(300);
  });

  it("refuses an answer that is larger than maxResponseBytes", async () => {
    srv.handler = (_req, res) => json(res, 200, { id: "x", name: "y".repeat(5000) });
    const err = await connect({ maxResponseBytes: 1000 }).getSandbox("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("the answer of the daemon is larger than 1000 bytes");
  });

  it("does not put a body that is not JSON in the error", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(200, { "content-type": "application/json" });
      res.end("{not json secret-body");
    };
    const err = await connect().getSandbox("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("the answer of the daemon is not valid JSON");
    expect(String((err as Error).stack)).not.toContain("secret-body");
  });

  it("does not follow a redirect", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(307, { location: "http://example.invalid/steal" });
      res.end();
    };
    const err = await connect().getSandbox("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).status).toBe(307);
    expect(srv.requests).toHaveLength(1);
  });

  it("refuses an answer with an unexpected status or no body", async () => {
    srv.handler = (_req, res) => json(res, 200, operation);
    const c = connect();
    const err = await c.createSandbox({ agent: "shell" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as Error).message).toBe("unexpected answer from the daemon (HTTP 200)");
    srv.handler = (_req, res) => {
      res.writeHead(200);
      res.end();
    };
    const empty = await c.getSandbox("x").catch((e: unknown) => e);
    expect(empty).toBeInstanceOf(SandpitError);
    expect((empty as Error).message).toBe("unexpected answer from the daemon (HTTP 200)");
  });

  it("stops a request when the signal aborts", async () => {
    srv.handler = () => undefined;
    const ac = new AbortController();
    const reason = new Error("stop now");
    setTimeout(() => ac.abort(reason), 50);
    const err = await connect().getSandbox("x", { signal: ac.signal }).catch((e: unknown) => e);
    expect(err).toBe(reason);
  });

  it("stops the wait before a new attempt when the signal aborts", async () => {
    const ac = new AbortController();
    srv.handler = (_req, res) => {
      res.socket?.destroy();
      ac.abort(new Error("cancelled"));
    };
    const err = await connect().createSandbox({ agent: "shell" }, { signal: ac.signal }).catch((e: unknown) => e);
    expect((err as Error).message).toBe("cancelled");
    expect(srv.requests).toHaveLength(1);
  });

  it("reads the error of a patch", async () => {
    srv.handler = (_req, res) => json(res, 409, { code: "conflict", message: "the sandbox is not in review mode" });
    const err = await connect().sandboxPatch("x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).code).toBe("conflict");
  });

  it("limits the text of a patch", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(200, { "content-type": "text/x-diff" });
      res.end("diff --git a/x b/x\n".repeat(100));
    };
    const c = connect();
    expect(await c.sandboxPatchText("x")).toBe("diff --git a/x b/x\n".repeat(100));
    const err = await c.sandboxPatchText("x", { maxBytes: 100 }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("the patch is larger than 100 bytes");
  });

  it("sets the User-Agent and leaves out an empty token", async () => {
    srv.handler = (_req, res) => json(res, 200, { status: "ok" });
    await connect({ token: "", userAgent: "my-tool/1.0" }).fetch("/v1/system/health");
    expect(srv.requests[0].headers["user-agent"]).toBe("my-tool/1.0");
    expect(srv.requests[0].headers.authorization).toBeUndefined();
  });

  it("keeps an Authorization header of the caller", async () => {
    srv.handler = (_req, res) => json(res, 200, { status: "ok" });
    await connect().fetch("/v1/system/health", { headers: { authorization: "Bearer sandpit_other" } });
    expect(srv.requests[0].headers.authorization).toBe("Bearer sandpit_other");
  });

  // refuseBrowsers is the rule of the daemon (internal/server/impl.go): it
  // refuses a request with an Origin header or a Sec-Fetch-Site or
  // Sec-Fetch-Mode header.
  function refuseBrowsers(ok: Handler): Handler {
    return (req, res, n) => {
      const h = req.headers;
      if (h.origin !== undefined || h["sec-fetch-site"] || h["sec-fetch-mode"]) {
        json(res, 403, { code: "forbidden", message: "the daemon does not accept requests from web browsers" });
        return;
      }
      ok(req, res, n);
    };
  }

  it("sends no header of a web browser", async () => {
    srv.handler = refuseBrowsers((_req, res) => json(res, 200, { status: "ok" }));
    const c = connect();
    expect((await c.health()).status).toBe("ok");
    const res = await c.fetch("/v1/system/health", {
      headers: { origin: "https://example.com", "sec-fetch-site": "cross-site", "Sec-Fetch-Dest": "empty" },
    });
    expect(res.status).toBe(200);
    await res.arrayBuffer();
    setGlobalOrigin("https://example.com");
    try {
      expect((await c.health()).status).toBe("ok");
    } finally {
      setGlobalOrigin(undefined);
    }
    expect(srv.requests).toHaveLength(3);
    for (const r of srv.requests) {
      expect(Object.keys(r.headers).filter(isBrowserHeader)).toEqual([]);
      expect(r.headers["user-agent"]).toMatch(/^sandpit-ts\//);
    }
  });

  it("removes the headers of a web browser with a dispatcher of the caller", async () => {
    srv.handler = refuseBrowsers((_req, res) => json(res, 200, { status: "ok" }));
    const agent = new Agent({ connect: { socketPath: srv.socket } });
    const c = connect({ dispatcher: agent });
    expect((await c.health()).status).toBe("ok");
    expect(Object.keys(srv.requests[0].headers).filter(isBrowserHeader)).toEqual([]);
    expect(withoutBrowserHeaders(c.dispatcher)).toBe(c.dispatcher);
    await c.close();
    expect(agent.closed).toBe(true);
  });

  it("removes the headers of a web browser in each form of the headers", () => {
    expect(isBrowserHeader("Origin")).toBe(true);
    expect(isBrowserHeader("SEC-FETCH-MODE")).toBe(true);
    expect(isBrowserHeader("sec-fetch-user")).toBe(true);
    expect(isBrowserHeader("originator")).toBe(false);
    expect(isBrowserHeader("sec-websocket-key")).toBe(false);
    expect(stripBrowserHeaders(null)).toBeNull();
    expect(stripBrowserHeaders(undefined)).toBeUndefined();
    const keep = { accept: "*/*" };
    expect(stripBrowserHeaders(keep)).toBe(keep);
    expect(stripBrowserHeaders({ accept: "*/*", "sec-fetch-mode": "cors", Origin: "x", "x-a": ["1", "2"] })).toEqual({
      accept: "*/*",
      "x-a": ["1", "2"],
    });
    expect(stripBrowserHeaders(["Origin", "x", "accept", "*/*", "Sec-Fetch-Site", "none", "x-a", "1"])).toEqual([
      "accept",
      "*/*",
      "x-a",
      "1",
    ]);
    const odd = ["origin", "x", "accept"];
    expect(stripBrowserHeaders(odd)).toBe(odd);
    const proto = stripBrowserHeaders(JSON.parse('{"__proto__":"a","origin":"x"}') as Record<string, string>);
    expect(Object.entries(proto as Record<string, string>)).toEqual([["__proto__", "a"]]);
    const pairs = stripBrowserHeaders(
      new Map<string, string>([
        ["accept", "*/*"],
        ["sec-fetch-mode", "cors"],
      ]),
    ) as Iterable<[string, string]>;
    expect(Array.isArray(pairs)).toBe(false);
    expect([...pairs]).toEqual([["accept", "*/*"]]);
    expect([...pairs]).toEqual([["accept", "*/*"]]);
  });

  it.skipIf(uid !== 0)("refuses a socket of another user", async () => {
    chownSync(srv.socket, 12345, 12345);
    try {
      const err = await connect().health().catch((e: unknown) => e);
      expect(err).toBeInstanceOf(UnreachableError);
      expect((err as Error).cause).toBeInstanceOf(ForeignDaemonError);
      expect((err as Error).message).toContain("belongs to another user (uid 12345)");
      expect(srv.requests).toHaveLength(0);
    } finally {
      chownSync(srv.socket, 0, 0);
    }
  });

  it("checks the owner of a socket", () => {
    expect(() => checkSocketOwner(srv.socket, uid)).not.toThrow();
    expect(() => checkSocketOwner("/nonexistent/x.sock", uid)).not.toThrow();
    if (uid !== 0) {
      expect(() => checkSocketOwner(srv.socket, uid + 1)).toThrow(ForeignDaemonError);
    }
  });
});
