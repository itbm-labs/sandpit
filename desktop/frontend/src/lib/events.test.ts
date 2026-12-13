import { renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { emit, listenerCount } from "../mock/runtime.ts";
import {
  dispatchBatch,
  EventNames,
  matches,
  MaxBatch,
  onDaemonState,
  onDropped,
  parseBatch,
  parseDaemon,
  startEvents,
  subscribe,
  useEvents,
} from "./events.ts";

const ev = (type: string, sandbox = "", seq = 1) => ({ seq, time: "2026-12-13T10:00:00Z", type, sandbox, data: { x: 1 } });

describe("parseBatch", () => {
  it("reads a list of events", () => {
    const r = parseBatch([ev("sandbox.state", "sb-1"), ev("alert")]);
    expect(r.dropped).toBe(0);
    expect(r.events.map((e) => e.type)).toEqual(["sandbox.state", "alert"]);
    expect(r.events[0].sandbox).toBe("sb-1");
  });

  it("reads an object with events and dropped", () => {
    expect(parseBatch({ events: [ev("alert")], dropped: 3 })).toMatchObject({ dropped: 3, events: [{ type: "alert" }] });
    expect(parseBatch({ dropped: 12 })).toEqual({ events: [], dropped: 12 });
  });

  it("skips items that are not events", () => {
    const r = parseBatch([null, 7, "x", [], {}, { type: "" }, { type: 5 }, { type: "ok", seq: "1", sandbox: 2, data: [] }]);
    expect(r.events).toEqual([{ seq: 0, time: "", type: "ok", sandbox: "", data: {} }]);
    expect(parseBatch("nope")).toEqual({ events: [], dropped: 0 });
    expect(parseBatch({ dropped: -1, events: "x" })).toEqual({ events: [], dropped: 0 });
  });

  it("keeps at most MaxBatch events", () => {
    const many = Array.from({ length: MaxBatch + 20 }, (_, i) => ev("alert", "", i));
    const r = parseBatch(many);
    expect(r.events).toHaveLength(MaxBatch);
    expect(r.dropped).toBe(20);
  });
});

describe("parseDaemon", () => {
  it("reads the state", () => {
    expect(parseDaemon({ connected: true, version: "1.0", pid: 5, socket: "unix:///s" })).toEqual({
      connected: true,
      version: "1.0",
      pid: 5,
      socket: "unix:///s",
      error: undefined,
    });
    expect(parseDaemon({ connected: false, error: "down" })?.error).toBe("down");
  });

  it("refuses other data", () => {
    expect(parseDaemon(null)).toBeNull();
    expect(parseDaemon({ connected: "yes" })).toBeNull();
    expect(parseDaemon([true])).toBeNull();
  });
});

describe("subscriptions", () => {
  it("filters by type and sandbox", () => {
    const e = parseBatch([ev("sandbox.state", "sb-1")]).events[0];
    expect(matches({}, e)).toBe(true);
    expect(matches({ types: ["sandbox.state"] }, e)).toBe(true);
    expect(matches({ types: ["alert"] }, e)).toBe(false);
    expect(matches({ sandbox: "sb-1" }, e)).toBe(true);
    expect(matches({ sandbox: "sb-2" }, e)).toBe(false);
  });

  it("gives events and drops to the listeners", () => {
    const got: string[] = [];
    const drops: number[] = [];
    const off = subscribe({ types: ["alert"] }, (e) => got.push(e.type));
    const offDrop = onDropped((n) => drops.push(n));
    dispatchBatch([ev("alert"), ev("sandbox.state")]);
    dispatchBatch({ dropped: 4 });
    off();
    offDrop();
    dispatchBatch([ev("alert")]);
    dispatchBatch({ dropped: 1 });
    expect(got).toEqual(["alert"]);
    expect(drops).toEqual([4]);
  });

  it("keeps going when a listener fails", () => {
    const spy = vi.spyOn(console, "error").mockImplementation(() => undefined);
    const got: number[] = [];
    subscribe({}, () => {
      throw new Error("boom");
    });
    subscribe({}, (e) => got.push(e.seq));
    dispatchBatch([ev("alert", "", 9)]);
    expect(got).toEqual([9]);
    expect(spy).toHaveBeenCalled();
  });

  it("listens to the Wails events once", () => {
    startEvents();
    startEvents();
    expect(listenerCount(EventNames.events)).toBe(1);
    expect(listenerCount(EventNames.daemon)).toBe(1);
    const got: string[] = [];
    const states: boolean[] = [];
    subscribe({}, (e) => got.push(e.type));
    onDaemonState((s) => states.push(s.connected));
    emit(EventNames.events, [ev("review", "sb-2")]);
    emit(EventNames.daemon, { connected: false, error: "x" });
    emit(EventNames.daemon, { bad: true });
    expect(got).toEqual(["review"]);
    expect(states).toEqual([false]);
  });

  it("useEvents subscribes while the component shows", () => {
    const cb = vi.fn();
    const drop = vi.fn();
    const { unmount, rerender } = renderHook(({ t }) => useEvents({ types: [t] }, cb, drop), { initialProps: { t: "alert" } });
    dispatchBatch([ev("alert"), ev("review")]);
    expect(cb).toHaveBeenCalledTimes(1);
    rerender({ t: "review" });
    dispatchBatch([ev("alert"), ev("review")]);
    expect(cb).toHaveBeenCalledTimes(2);
    dispatchBatch({ dropped: 2 });
    expect(drop).toHaveBeenCalledWith(2);
    unmount();
    dispatchBatch([ev("review")]);
    expect(cb).toHaveBeenCalledTimes(2);
  });
});
