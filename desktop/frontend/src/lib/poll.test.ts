import { renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Poller, usePoll } from "./poll.ts";

function setVisible(v: boolean) {
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (v ? "visible" : "hidden") });
  document.dispatchEvent(new Event("visibilitychange"));
}

describe("Poller", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    setVisible(true);
  });
  afterEach(() => {
    vi.useRealTimers();
    setVisible(true);
  });

  it("runs at once and then at the interval", async () => {
    const fn = vi.fn().mockResolvedValue(undefined);
    const p = new Poller(fn, 3000);
    p.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(2999);
    expect(fn).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(fn).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(3000);
    expect(fn).toHaveBeenCalledTimes(3);
    p.stop();
    await vi.advanceTimersByTimeAsync(10000);
    expect(fn).toHaveBeenCalledTimes(3);
  });

  it("never runs two calls at the same time", async () => {
    let running = 0;
    let most = 0;
    const fn = vi.fn(async () => {
      running++;
      most = Math.max(most, running);
      await new Promise((r) => setTimeout(r, 5000));
      running--;
    });
    const p = new Poller(fn, 1000);
    p.start();
    p.refresh();
    p.refresh();
    await vi.advanceTimersByTimeAsync(20000);
    p.stop();
    expect(most).toBe(1);
  });

  it("runs again after the current run when refresh comes during a run", async () => {
    let release: () => void = () => undefined;
    const fn = vi.fn(() => new Promise<void>((r) => (release = r)));
    const p = new Poller(fn, 60000);
    p.start();
    await vi.advanceTimersByTimeAsync(0);
    p.refresh();
    expect(fn).toHaveBeenCalledTimes(1);
    release();
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(2);
    release();
    p.stop();
  });

  it("refresh runs at once when no run is waiting", async () => {
    const fn = vi.fn().mockResolvedValue(undefined);
    const p = new Poller(fn, 60000);
    p.start();
    await vi.advanceTimersByTimeAsync(0);
    p.refresh();
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(2);
    p.stop();
  });

  it("waits while the page is hidden", async () => {
    const fn = vi.fn().mockResolvedValue(undefined);
    const p = new Poller(fn, 3000);
    p.start();
    await vi.advanceTimersByTimeAsync(0);
    setVisible(false);
    await vi.advanceTimersByTimeAsync(30000);
    expect(fn).toHaveBeenCalledTimes(1);
    setVisible(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(2);
    p.stop();
  });

  it("keeps going after a failure", async () => {
    const spy = vi.spyOn(console, "error").mockImplementation(() => undefined);
    const fn = vi.fn(async () => {
      throw new Error("fail");
    });
    const p = new Poller(fn, 1000);
    p.start();
    await vi.advanceTimersByTimeAsync(1000);
    expect(fn).toHaveBeenCalledTimes(2);
    expect(spy).toHaveBeenCalled();
    p.stop();
  });

  it("aborts the signal of the run that has not ended at stop", async () => {
    const signals: AbortSignal[] = [];
    const fn = vi.fn((s: AbortSignal) => {
      signals.push(s);
      return signals.length === 1 ? Promise.resolve() : new Promise<void>(() => undefined);
    });
    const p = new Poller(fn, 1000);
    p.start();
    await vi.advanceTimersByTimeAsync(1000);
    expect(fn).toHaveBeenCalledTimes(2);
    p.stop();
    expect(signals[1].aborted).toBe(true);
    expect(signals[0].aborted).toBe(false);
  });

  it("gives each run a new signal", async () => {
    // A run can add a listener to its signal (CancellablePromise.cancelOn
    // does). A new signal for each run lets the listeners of the earlier
    // runs go away, so a long poll does not keep their data.
    const signals: AbortSignal[] = [];
    const fn = vi.fn(async (s: AbortSignal) => {
      signals.push(s);
      s.addEventListener("abort", () => undefined);
    });
    const p = new Poller(fn, 1000);
    p.start();
    await vi.advanceTimersByTimeAsync(3000);
    p.stop();
    expect(signals.length).toBe(4);
    expect(new Set(signals).size).toBe(4);
  });
});

describe("usePoll", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("polls while mounted and enabled", async () => {
    const fn = vi.fn().mockResolvedValue(undefined);
    const { rerender, unmount, result } = renderHook(({ on }) => usePoll(fn, 3000, on), { initialProps: { on: true } });
    await vi.advanceTimersByTimeAsync(3000);
    expect(fn).toHaveBeenCalledTimes(2);
    result.current();
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(3);
    rerender({ on: false });
    await vi.advanceTimersByTimeAsync(9000);
    expect(fn).toHaveBeenCalledTimes(3);
    rerender({ on: true });
    await vi.advanceTimersByTimeAsync(0);
    expect(fn).toHaveBeenCalledTimes(4);
    unmount();
    await vi.advanceTimersByTimeAsync(9000);
    expect(fn).toHaveBeenCalledTimes(4);
  });
});
