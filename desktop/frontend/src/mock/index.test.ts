// The mock covers every bound method: each method of the generated
// bindings has a mock in index.ts, so that every screen runs in the mock.

import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { DisplayService, SandboxService, SystemService } from "../lib/services.ts";
import { mockCalls, mockState, resetMock, servicesPkg } from "./index.ts";
import { fnv32a, registeredMethods } from "./runtime.ts";

const bindings = join(__dirname, "..", "bindings", "github.com", "itbm-labs", "sandpit", "desktop", "internal", "services");

function boundMethods(): Array<{ file: string; fn: string; id: number }> {
  const out: Array<{ file: string; fn: string; id: number }> = [];
  for (const file of readdirSync(bindings)) {
    if (!file.endsWith("service.ts")) {
      continue;
    }
    const text = readFileSync(join(bindings, file), "utf8");
    const re = /export function (\w+)\([^)]*\)[^{]*\{\s*return \$Call\.ByID\((\d+)/g;
    for (const m of text.matchAll(re)) {
      out.push({ file, fn: m[1], id: Number(m[2]) });
    }
  }
  return out;
}

describe("mock coverage", () => {
  it("finds the bound methods", () => {
    const all = boundMethods();
    expect(all.length).toBeGreaterThan(50);
    expect(all.some((m) => m.file === "sandboxservice.ts" && m.fn === "List")).toBe(true);
  });

  it("has a mock for each bound method", () => {
    const mocked = new Map(registeredMethods().map((m) => [m.id, m.name]));
    const missing = boundMethods().filter((m) => !mocked.has(m.id));
    expect(missing, "add a mock for each method to src/mock/index.ts").toEqual([]);
  });

  it("computes the IDs as the binding generator does", () => {
    expect(fnv32a(`${servicesPkg}.SandboxService.List`)).toBe(1772618549);
  });
});

describe("mock services", () => {
  it("records the calls", async () => {
    await SandboxService.Stop("sb-7f3a9c");
    expect(mockCalls("SandboxService.Stop")).toEqual([{ method: "SandboxService.Stop", args: ["sb-7f3a9c"] }]);
  });

  it("fails with the cause object of the Go side", async () => {
    const err = await SandboxService.Get("nope").then(
      () => null,
      (e: unknown) => e as Error & { cause: unknown },
    );
    expect(err?.cause).toEqual({ code: "not_found", message: 'sandbox "nope" not found', hint: "" });
  });

  it("refuses the daemon calls while the daemon is down", async () => {
    resetMock("down");
    await expect(SandboxService.List()).rejects.toMatchObject({ cause: { code: "unavailable" } });
    expect((await SystemService.State()).connected).toBe(false);
    await SystemService.StartDaemon();
    expect(await SandboxService.List()).toHaveLength(4);
  });

  it("returns copies of its state", async () => {
    const a = await SandboxService.List();
    a![0].sandbox.name = "changed";
    const b = await SandboxService.List();
    expect(b![0].sandbox.name).not.toBe("changed");
  });

  it("makes, restores and removes checkpoints, and forks", async () => {
    const id = "sb-7f3a9c";
    mockState().checkpoints = {};
    const run = async (op: Promise<{ id: string } | null>) => SandboxService.Wait((await op)!.id);
    await run(SandboxService.CreateCheckpoint(id, { name: "before" }));
    await expect(SandboxService.CreateCheckpoint(id, { name: "before" })).rejects.toMatchObject({ cause: { code: "conflict" } });
    await run(SandboxService.RestoreCheckpoint(id, "before", {}));
    expect((await SandboxService.Checkpoints(id))!.map((c) => c.reason)).toEqual(["manual", "restore"]);
    expect((await SandboxService.Get(id))!.checkpoints).toBe(2);
    expect((await SandboxService.DiffCheckpoint(id, "before", "latest", true))!.to).not.toBe("current");
    await run(SandboxService.Fork(id, { name: "try", checkpoint: "before" }));
    const fork = await SandboxService.Get("try");
    expect(fork).toMatchObject({ state: "stopped", forked_from: { id } });
    expect(fork!.checkpoints).toBeUndefined();
    await SandboxService.RemoveCheckpoint(id, "before");
    await expect(SandboxService.RestoreCheckpoint(id, "before", {})).rejects.toMatchObject({ cause: { code: "not_found" } });
  });

  it("gives no ID again after a reset", async () => {
    const before = await DisplayService.Open("sb-7f3a9c");
    resetMock("demo", { opDelay: 0 });
    const after = await DisplayService.Open("sb-7f3a9c");
    // The Close of the display of an earlier test comes late.
    await DisplayService.Close(before!.session_id);
    expect(Object.keys(mockState().displays)).toEqual([after!.session_id]);
  });

  it("runs operations to their end", async () => {
    const op = await SandboxService.Stop("sb-7f3a9c");
    const done = await SandboxService.Wait(op!.id);
    expect(done?.state).toBe("succeeded");
    expect((await SandboxService.Get("sb-7f3a9c"))?.state).toBe("stopped");
  });
});
