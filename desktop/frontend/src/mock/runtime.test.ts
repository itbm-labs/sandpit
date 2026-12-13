import { describe, expect, it, vi } from "vitest";
import { Call, emit, Events, fnv32a, listenerCount, MockSocket, registerMethod, registerStream, Stream } from "./runtime.ts";

describe("mock runtime", () => {
  it("hashes names with FNV-1a", () => {
    expect(fnv32a("")).toBe(0x811c9dc5);
    expect(fnv32a("a")).toBe(0xe40c292c);
  });

  it("calls a method by ID and by name", async () => {
    registerMethod("test.Svc.Add", (a: number, b: number) => a + b);
    expect(await Call.ByID(fnv32a("test.Svc.Add"), 2, 3)).toBe(5);
    expect(await Call.ByName("test.Svc.Add", 1, 1)).toBe(2);
    await expect(Call.ByID(1, 2)).rejects.toBeInstanceOf(ReferenceError);
  });

  it("delivers events to On, Once and OnMultiple", () => {
    const on = vi.fn();
    const once = vi.fn();
    const twice = vi.fn();
    const off = Events.On("x", on);
    Events.Once("x", once);
    Events.OnMultiple("x", twice, 2);
    emit("x", { a: 1 });
    emit("x", { a: 2 });
    emit("x", { a: 3 });
    expect(on).toHaveBeenCalledTimes(3);
    expect(on.mock.calls[0][0].data).toEqual({ a: 1 });
    expect(once).toHaveBeenCalledTimes(1);
    expect(twice).toHaveBeenCalledTimes(2);
    off();
    expect(listenerCount("x")).toBe(0);
  });

  it("opens a stream and passes messages", async () => {
    registerStream("echo", (peer) => {
      peer.onmessage = (data) => peer.send(data);
    });
    const s = Stream("echo");
    const got = new Promise<ArrayBuffer>((resolve) => {
      s.onmessage = (e) => resolve(e.data as ArrayBuffer);
    });
    await new Promise<void>((resolve) => (s.onopen = () => resolve()));
    expect(s.readyState).toBe(MockSocket.OPEN);
    s.send(new Uint8Array([1, 2, 3]));
    expect(Array.from(new Uint8Array(await got))).toEqual([1, 2, 3]);
    const closed = new Promise<CloseEvent>((resolve) => (s.onclose = resolve));
    s.close();
    expect((await closed).code).toBe(1000);
  });

  it("fails a stream with no handler", async () => {
    const s = Stream("no-such-stream");
    const closed = await new Promise<CloseEvent>((resolve) => s.addEventListener("close", (e) => resolve(e as CloseEvent)));
    expect(closed.code).toBe(1011);
  });
});
