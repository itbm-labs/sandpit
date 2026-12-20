// Tests of the token and of mutual TLS against the fake daemon.

import { X509Certificate } from "node:crypto";
import { chmodSync, copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  Reason,
  Sandpit,
  SandpitError,
  TLSBundleError,
  UnreachableError,
  isForbidden,
  isUnauthenticated,
  parseTLSBundle,
  readTLSBundle,
} from "../src/index.js";
import { certificateURIs } from "../src/tls.js";
import { startFake, type Fake } from "./fake.js";

describe("token on the Unix socket", () => {
  let fake: Fake;

  beforeAll(async () => {
    fake = await startFake("--require-token", "--scope", "read");
  });

  afterAll(async () => {
    await fake?.stop();
  });

  it("gives unauthenticated with no token and with a wrong token", async () => {
    const none = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    const err = await none.health().catch((e: unknown) => e);
    expect(isUnauthenticated(err)).toBe(true);
    expect((err as SandpitError).status).toBe(401);
    await none.close();
    const wrong = Sandpit.connect({ host: fake.env.SANDPIT_HOST, token: "sandpit_AAAAAAAAAAAAAAAA_wrong" });
    expect(isUnauthenticated(await wrong.health().catch((e: unknown) => e))).toBe(true);
    await wrong.close();
  });

  it("sends the token and gives forbidden for a scope that is too low", async () => {
    expect(fake.token).toMatch(/^sandpit_/);
    const sp = Sandpit.fromEnv({}, { SANDPIT_HOST: fake.env.SANDPIT_HOST, SANDPIT_TOKEN: fake.token });
    const info = await sp.systemInfo();
    expect(info.version).toBeTruthy();
    const err = await sp.createSandbox({ agent: "shell", mode: "mountless" }).catch((e: unknown) => e);
    expect(isForbidden(err)).toBe(true);
    expect((err as SandpitError).reason).toBe(Reason.InsufficientScope);
    expect((err as Error).message).not.toContain(fake.token);
    await sp.close();
  });
});

describe("mutual TLS", () => {
  let fake: Fake;
  let dir: string;

  beforeAll(async () => {
    fake = await startFake("--tls", "127.0.0.1:0");
    dir = mkdtempSync(join(tmpdir(), "sdk-tls-"));
  });

  afterAll(async () => {
    await fake?.stop();
    if (dir) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("connects with the client bundle from the environment", async () => {
    expect(fake.env.SANDPIT_HOST).toMatch(/^tcp:\/\/127\.0\.0\.1:\d+$/);
    const sp = Sandpit.fromEnv({}, { SANDPIT_HOST: fake.env.SANDPIT_HOST, SANDPIT_TLS_BUNDLE: fake.env.SANDPIT_TLS_BUNDLE });
    expect(sp.remote).toBe(true);
    expect(sp.socket).toBe("");
    expect(sp.baseUrl).toBe(fake.env.SANDPIT_HOST.replace("tcp://", "https://"));
    const info = await sp.systemInfo();
    expect(info.client?.transport).toBe("tls");
    expect((await sp.listSandboxes()).length).toBeGreaterThan(0);
    await sp.close();
  });

  it("connects with explicit TLS settings and the token", async () => {
    const b = readTLSBundle(fake.env.SANDPIT_TLS_BUNDLE);
    const sp = Sandpit.connect({
      host: fake.env.SANDPIT_HOST,
      token: fake.token,
      tls: { ca: b.ca_pem, cert: b.cert_pem, key: b.key_pem },
    });
    expect((await sp.health()).status).toBeTruthy();
    await sp.close();
  });

  it("gives unauthenticated with TLS settings and no token", async () => {
    const b = readTLSBundle(fake.env.SANDPIT_TLS_BUNDLE);
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST, tls: { ca: b.ca_pem, cert: b.cert_pem, key: b.key_pem } });
    expect(isUnauthenticated(await sp.health().catch((e: unknown) => e))).toBe(true);
    await sp.close();
  });

  it("refuses a server certificate of another CA", async () => {
    const b = readTLSBundle(fake.env.SANDPIT_TLS_BUNDLE);
    // The client certificate is not a CA of the server certificate.
    const sp = Sandpit.connect({
      host: fake.env.SANDPIT_HOST,
      token: fake.token,
      tls: { ca: b.cert_pem, cert: b.cert_pem, key: b.key_pem },
    });
    const err = await sp.health().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(UnreachableError);
    expect((err as UnreachableError).socket).toBe(fake.env.SANDPIT_HOST);
    expect((err as Error).message).not.toContain(fake.token);
    await sp.close();
  });

  it("refuses a bundle that other users can read", () => {
    const p = join(dir, "open.json");
    copyFileSync(fake.env.SANDPIT_TLS_BUNDLE, p);
    chmodSync(p, 0o644);
    expect(() => readTLSBundle(p)).toThrow(/chmod 600/);
    expect(() => Sandpit.connect({ host: fake.env.SANDPIT_HOST, tlsBundle: p })).toThrow(TLSBundleError);
    chmodSync(p, 0o600);
    expect(readTLSBundle(p).format).toBe("sandpit-tls-client/1");
  });

  it("refuses a bundle that is not a regular file or too large", () => {
    expect(() => readTLSBundle(dir)).toThrow(/not a regular file/);
    const big = join(dir, "big.json");
    writeFileSync(big, " ".repeat(64 * 1024 + 1), { mode: 0o600 });
    expect(() => readTLSBundle(big)).toThrow(/larger than 65536 bytes/);
  });

  it("checks the fields of a bundle", () => {
    const text = readFileSync(fake.env.SANDPIT_TLS_BUNDLE, "utf8");
    const good = JSON.parse(text) as Record<string, unknown>;
    expect(parseTLSBundle(text).name).toBe(good.name);
    const bad = (change: Record<string, unknown>): string => {
      try {
        parseTLSBundle(JSON.stringify({ ...good, ...change }));
      } catch (err) {
        expect(err).toBeInstanceOf(TLSBundleError);
        return (err as Error).message;
      }
      return "";
    };
    expect(bad({ format: "sandpit-tls-client/2" })).toMatch(/has the format "sandpit-tls-client\/2"/);
    expect(bad({ host: "ssh://server" })).toMatch(/not a valid tcp:\/\/host:port/);
    expect(bad({ host: "tcp://server" })).toMatch(/not a valid tcp:\/\/host:port/);
    const token = good.token as Record<string, unknown>;
    expect(bad({ token: { ...token, value: "" } })).toMatch(/no token/);
    expect(bad({ token: { ...token, value: "bad value" } })).toMatch(/not allowed/);
    expect(bad({ token: { ...token, token: { ...(token.token as object), id: "another" } } })).toMatch(/another token/);
    expect(bad({ ca_pem: "nothing" })).toMatch(/no valid CA/);
    expect(bad({ key_pem: good.ca_pem })).toMatch(/certificate or its key/);
    expect(bad({ cert_pem: good.ca_pem })).toMatch(/certificate or its key/);
    expect(() => parseTLSBundle("[1]")).toThrow(/not a valid JSON object/);
    expect(() => parseTLSBundle("{")).toThrow(/not a valid JSON object/);
    for (const msg of [bad({ ca_pem: "x" }), bad({ key_pem: "y" })]) {
      expect(msg).not.toContain(String(token.value));
      expect(msg).not.toContain("PRIVATE KEY");
    }
  });

  it("reads the token ID in the client certificate", () => {
    const b = readTLSBundle(fake.env.SANDPIT_TLS_BUNDLE);
    const uris = certificateURIs(new X509Certificate(b.cert_pem));
    expect(uris).toContain(`sandpit:token:${b.token.token.id}`);
  });

  it("refuses an expired client certificate", () => {
    const p = join(dir, "bundle.json");
    copyFileSync(fake.env.SANDPIT_TLS_BUNDLE, p);
    chmodSync(p, 0o600);
    expect(() => readTLSBundle(p, new Date("2999-01-01T00:00:00Z"))).toThrow(/expired at/);
  });
});
