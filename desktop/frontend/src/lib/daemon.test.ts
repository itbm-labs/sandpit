import { act, renderHook, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState } from "../mock/index.ts";
import { emit } from "../mock/runtime.ts";
import { checkDaemon, startDaemon, startDaemonWatch, useDaemon } from "./daemon.ts";
import { EventNames, startEvents } from "./events.ts";

describe("daemon state", () => {
  it("asks the state at the start", async () => {
    const { result } = renderHook(() => useDaemon());
    expect(result.current.known).toBe(false);
    startDaemonWatch();
    await waitFor(() => expect(result.current.known).toBe(true));
    expect(result.current.connected).toBe(true);
    expect(result.current.version).toBe("0.3.0");
  });

  it("takes the state from the events", async () => {
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.connected).toBe(true));
    act(() => emit(EventNames.daemon, { connected: false, error: "the daemon stopped" }));
    expect(result.current.connected).toBe(false);
    expect(result.current.error).toBe("the daemon stopped");
  });

  it("starts the daemon", async () => {
    mockState().daemonUp = false;
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.known).toBe(true));
    expect(result.current.connected).toBe(false);
    expect(result.current.error).toContain("not reachable");
    let failed: unknown = "x";
    await act(async () => {
      failed = await startDaemon();
    });
    expect(failed).toBeNull();
    expect(result.current.connected).toBe(true);
    expect(result.current.starting).toBe(false);
    expect(mockCalls("SystemService.StartDaemon")).toHaveLength(1);
  });

  it("keeps the message and the hint of a start that failed until the daemon answers", async () => {
    mockState().daemonUp = false;
    mockState().startError = { code: "unavailable", message: "cannot start the daemon: no runsc", hint: "Install runsc." };
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.known).toBe(true));
    await act(async () => {
      expect((await startDaemon())?.message).toBe("cannot start the daemon: no runsc");
    });
    expect(result.current.starting).toBe(false);
    expect(result.current.startError).toEqual({ code: "unavailable", message: "cannot start the daemon: no runsc", hint: "Install runsc." });
    act(() => emit(EventNames.daemon, { connected: true, version: "0.3.0" }));
    expect(result.current.startError).toBeNull();
    act(() => emit(EventNames.daemon, { connected: false, error: "the daemon stopped" }));
    expect(result.current.startError).toBeNull();
  });

  it("follows the start of the daemon by the app", async () => {
    mockState().daemonUp = false;
    mockState().daemonStart = { running: true };
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.known).toBe(true));
    expect(result.current.starting).toBe(true);
    // The start ends before the event stream connects: the store asks.
    mockState().daemonUp = true;
    mockState().daemonStart = { running: false };
    act(() => emit(EventNames.daemonStart, { running: false }));
    await waitFor(() => expect(result.current.connected).toBe(true));
    expect(result.current.starting).toBe(false);
  });

  it("does not go back to an old state of the start", async () => {
    mockState().daemonStart = { running: true };
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.starting).toBe(true));
    // The start ends while the answer of a check is on its way.
    await act(async () => {
      const check = checkDaemon();
      emit(EventNames.daemonStart, { running: false });
      await check;
    });
    expect(result.current.connected).toBe(true);
    expect(result.current.starting).toBe(false);
  });

  it("sees the end of a start when its event gets lost", async () => {
    mockState().daemonStart = { running: true };
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.starting).toBe(true));
    mockState().daemonStart = { running: false };
    await waitFor(() => expect(result.current.starting).toBe(false), { timeout: 5000 });
  });

  it("drops start events that are not valid", async () => {
    mockState().daemonUp = false;
    startEvents();
    startDaemonWatch();
    const { result } = renderHook(() => useDaemon());
    await waitFor(() => expect(result.current.known).toBe(true));
    act(() => {
      emit(EventNames.daemonStart, null);
      emit(EventNames.daemonStart, { running: "yes" });
      emit(EventNames.daemonStart, { running: false, error: { message: `a\u202eb`, code: 7 } });
    });
    expect(result.current.starting).toBe(false);
    expect(result.current.startError).toEqual({ code: "internal", message: "a\ufffdb", hint: "" });
  });

  it("checks again on request", async () => {
    startDaemonWatch();
    await checkDaemon();
    expect(mockCalls("SystemService.State").length).toBeGreaterThanOrEqual(1);
  });
});
