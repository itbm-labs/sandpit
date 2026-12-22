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
    let failed = "x";
    await act(async () => {
      failed = await startDaemon();
    });
    expect(failed).toBe("");
    expect(result.current.connected).toBe(true);
    expect(result.current.starting).toBe(false);
    expect(mockCalls("SystemService.StartDaemon")).toHaveLength(1);
  });

  it("checks again on request", async () => {
    startDaemonWatch();
    await checkDaemon();
    expect(mockCalls("SystemService.State").length).toBeGreaterThanOrEqual(1);
  });
});
