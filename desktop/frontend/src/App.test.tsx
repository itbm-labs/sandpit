// The shell of the app: the start route, the sidebar, the daemon banner
// and the screens that later work packages add.

import { render, screen, waitFor } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "./App.tsx";
import { startDaemonWatch } from "./lib/daemon.ts";
import { startEvents } from "./lib/events.ts";
import { resetMock } from "./mock/index.ts";

describe("<App>", () => {
  // main.tsx starts the events and the daemon watch before the app. A
  // test starts the daemon watch after it selects the scenario.
  beforeEach(() => {
    startEvents();
  });

  it("goes to the Sandboxes screen at the start", async () => {
    render(<App />);
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes"));
    expect(await screen.findByTestId("screen-sandboxes")).toBeTruthy();
    expect(screen.getByTestId("nav-sandboxes").getAttribute("aria-current")).toBe("page");
  });

  it("keeps a route that comes before the start effect", async () => {
    // A layout effect runs after the first render of the app and before
    // its effects, as a route from the Go side at the start can.
    function ShowRoute() {
      useLayoutEffect(() => {
        window.location.hash = "#/policy";
      }, []);
      return null;
    }
    render(
      <>
        <App />
        <ShowRoute />
      </>,
    );
    expect(await screen.findByTestId("screen-policy")).toBeTruthy();
    expect(window.location.hash).toBe("#/policy");
  });

  it("shows the number of open approvals in the sidebar", async () => {
    startDaemonWatch();
    render(<App />);
    const badge = await screen.findByTestId("approvals-badge");
    expect(badge.textContent).toBe("1");
  });

  it("shows the banner while the daemon is down", async () => {
    resetMock("down", { opDelay: 0 });
    startDaemonWatch();
    window.location.hash = "#/sandboxes";
    render(<App />);
    const banner = await screen.findByTestId("daemon-banner");
    expect(banner.textContent).toContain("Start the daemon");
  });

  it("shows Not found for an unknown route", async () => {
    window.location.hash = "#/no-such-screen";
    render(<App />);
    expect(await screen.findByTestId("not-found")).toBeTruthy();
  });

  it("shows the approval route without the sidebar", async () => {
    window.location.hash = "#/approval";
    render(<App />);
    await waitFor(() => expect(document.querySelector("main.bare")).not.toBeNull());
    expect(screen.queryByTestId("nav-sandboxes")).toBeNull();
  });
});
