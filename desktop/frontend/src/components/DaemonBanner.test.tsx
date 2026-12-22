// The daemon banner shows the cause of the outage that happens now. The
// test file has its own module state, so the changed mock method stays in
// this file.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startDaemonWatch } from "../lib/daemon.ts";
import { startEvents } from "../lib/events.ts";
import { resetMock, servicesPkg } from "../mock/index.ts";
import { emit, registerMethod } from "../mock/runtime.ts";
import { DaemonBanner } from "./DaemonBanner.tsx";

describe("<DaemonBanner>", () => {
  it("shows the cause of a new outage, not the error of an old start", async () => {
    resetMock("down", { opDelay: 0 });
    registerMethod(`${servicesPkg}.SystemService.StartDaemon`, () => ({
      connected: false,
      socket: "",
      error: "sandpitd is not installed",
    }));
    startEvents();
    startDaemonWatch();
    render(<DaemonBanner />);
    const banner = await screen.findByTestId("daemon-banner");
    fireEvent.click(within(banner).getByRole("button", { name: "Start the daemon" }));
    await waitFor(() => expect(screen.getByTestId("daemon-banner").textContent).toContain("sandpitd is not installed"));

    act(() => emit("sandpit:daemon", { connected: true, version: "0.3.0", socket: "" }));
    expect(screen.queryByTestId("daemon-banner")).toBeNull();

    act(() => emit("sandpit:daemon", { connected: false, socket: "", error: "the daemon stopped" }));
    const again = screen.getByTestId("daemon-banner");
    expect(again.textContent).toContain("the daemon stopped");
    expect(again.textContent).not.toContain("sandpitd is not installed");
  });
});
