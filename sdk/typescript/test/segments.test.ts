// Tests of the path rules of the requests: the client refuses a path
// segment that the URL parser would remove, and builds the path of the
// files API.

import fc from "fast-check";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { Sandpit, filesPath } from "../src/index.js";
import { checkPathSegments } from "../src/http.js";
import { startFake, type Fake } from "./fake.js";

describe("checkPathSegments", () => {
  it('refuses only an empty, "." or ".." ID', () => {
    fc.assert(
      fc.property(fc.oneof(fc.string({ maxLength: 6 }), fc.constantFrom("", ".", "..", "%2e", "%2E.", "...")), (id) => {
        const path = `/v1/sandboxes/${encodeURIComponent(id)}/start`;
        const bad = id === "" || id === "." || id === "..";
        if (bad) {
          expect(() => checkPathSegments(path)).toThrow(TypeError);
        } else {
          expect(() => checkPathSegments(path)).not.toThrow();
        }
      }),
    );
  });

  it("refuses the %2e form and does not check the query", () => {
    expect(() => checkPathSegments("/v1/sandboxes/%2e%2E/x")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/%2E")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes//x")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/a/")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/a/files?path=/../x")).not.toThrow();
    expect(() => checkPathSegments("/v1/events#..")).not.toThrow();
  });

  it('reads tabs, line breaks and "\\" as the URL parser does', () => {
    expect(() => checkPathSegments("/v1/sandboxes/.\t./x")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/%2\ne/x")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/x\\..")).toThrow(TypeError);
    expect(() => checkPathSegments("/\\server/v1/x")).toThrow(TypeError);
    expect(() => checkPathSegments("/v1/sandboxes/a%5Cb/x")).not.toThrow();
  });
});

describe("filesPath", () => {
  it("puts the path in the query", () => {
    expect(filesPath("sb", "/home/a b")).toBe("/v1/sandboxes/sb/files?path=%2Fhome%2Fa+b");
    expect(filesPath("sb", "/x", true)).toBe("/v1/sandboxes/sb/files?path=%2Fx&follow_links=true");
    expect(filesPath("a/b", "/x")).toBe("/v1/sandboxes/a%2Fb/files?path=%2Fx");
  });

  it("refuses an empty path and a NUL character", () => {
    expect(() => filesPath("sb", "")).toThrow(TypeError);
    expect(() => filesPath("sb", "/a\0b")).toThrow(TypeError);
  });
});

describe("path segments with the fake daemon", () => {
  let fake: Fake;
  let sp: Sandpit;

  beforeAll(async () => {
    fake = await startFake();
    sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
  });

  afterAll(async () => {
    await sp?.close();
    await fake?.stop();
  });

  it('refuses an ID "." or ".." before it sends a request', async () => {
    for (const id of [".", "..", ""]) {
      await expect(sp.getSandbox(id)).rejects.toThrow(TypeError);
      await expect(sp.startSandbox(id)).rejects.toThrow(TypeError);
      await expect(sp.copyFrom(id, "/x")).rejects.toThrow(TypeError);
      await expect(sp.attach(id)).rejects.toThrow(TypeError);
      await expect(sp.dialSSH(id)).rejects.toThrow(TypeError);
      await expect(sp.dialPort(id, 80)).rejects.toThrow(TypeError);
    }
    await expect(sp.fetch("/v1/sandboxes/../system/info")).rejects.toThrow(TypeError);
    await expect(sp.fetch("/v1/sandboxes/%2e%2e/system/info")).rejects.toThrow(TypeError);
    await expect(sp.fetch("/v1/sandboxes/x\\..\\..\\system/info")).rejects.toThrow(TypeError);
  });

  it("still finds a sandbox with a normal ID", async () => {
    expect((await sp.getSandbox("sdk-claude")).name).toBe("sdk-claude");
  });
});
