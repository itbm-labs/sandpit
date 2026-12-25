// The shell of the app: the start route, the sidebar, the page and the
// banner while the daemon is down, and the messages about the jobs.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { beforeEach, describe, expect, it } from "vitest";
import { App } from "./App.tsx";
import { startDaemonWatch } from "./lib/daemon.ts";
import { startEvents } from "./lib/events.ts";
import { startJobs } from "./lib/jobs.ts";
import { navigate } from "./lib/router.ts";
import { JobService } from "./lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "./mock/index.ts";
import { emit } from "./mock/runtime.ts";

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

  it("shows the number of agents that wait for the user", async () => {
    startDaemonWatch();
    render(<App />);
    const badge = await screen.findByTestId("agents-badge");
    expect(badge.textContent).toBe("1");
    expect(badge.getAttribute("aria-label")).toBe("1 agent waits for you");
    const st = mockState().sandboxes[0].agent_status;
    if (st) {
      st.state = "working" as typeof st.state;
    }
    act(() => sendEvents([{ type: "agent.state", sandbox: "claude-sandpit", data: {} }]));
    await waitFor(() => expect(screen.queryByTestId("agents-badge")).toBeNull());
  });

  it("shows no old number in the sidebar when the daemon goes away", async () => {
    startDaemonWatch();
    render(<App />);
    await screen.findByTestId("approvals-badge");
    await screen.findByTestId("agents-badge");
    act(() => {
      mockState().daemonUp = false;
      emit("sandpit:daemon", { connected: false, error: "the daemon stopped" });
    });
    expect(screen.queryByTestId("approvals-badge")).toBeNull();
    expect(screen.queryByTestId("agents-badge")).toBeNull();
  });

  it("shows a page with Start in place of a screen that cannot load", async () => {
    resetMock("down", { opDelay: 0 });
    startDaemonWatch();
    window.location.hash = "#/sandboxes";
    render(<App />);
    const page = await screen.findByTestId("no-daemon");
    expect(page.textContent).toContain("The daemon does not run");
    expect(screen.queryByTestId("screen-sandboxes")).toBeNull();
    expect(screen.queryByTestId("daemon-banner")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Start the daemon" }));
    expect(await screen.findByTestId("screen-sandboxes")).toBeTruthy();
    expect(screen.queryByTestId("no-daemon")).toBeNull();
    expect(mockCalls("SystemService.StartDaemon")).toHaveLength(1);
  });

  it("tells that the app starts the daemon, and why the start failed", async () => {
    const st = resetMock("down", { opDelay: 0 });
    st.daemonStart = { running: true };
    startDaemonWatch();
    window.location.hash = "#/policy";
    render(<App />);
    const page = await screen.findByTestId("no-daemon");
    expect(page.dataset.state).toBe("starting");
    expect(page.textContent).toContain("Starting the daemon…");
    expect(screen.queryByRole("button", { name: "Start the daemon" })).toBeNull();
    act(() => emit("sandpit:daemon-start", { running: false, error: { code: "unavailable", message: "sandpitd is not installed", hint: "Install Sandpit again." } }));
    expect(page.dataset.state).toBe("failed");
    expect(page.textContent).toContain("sandpitd is not installed");
    expect(page.textContent).toContain("Install Sandpit again.");
    expect(screen.getByRole("link", { name: "open the daemon log" }).getAttribute("href")).toBe("#/settings/log");
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("keeps the screen with a banner when the daemon goes away, until the user opens another screen", async () => {
    startDaemonWatch();
    window.location.hash = "#/sandboxes";
    render(<App />);
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row")).toHaveLength(4));
    await waitFor(() => expect(screen.getByTestId("daemon-status").textContent).toContain("Daemon connected"));
    act(() => {
      mockState().daemonUp = false;
      emit("sandpit:daemon", { connected: false, error: "the daemon stopped" });
    });
    expect(screen.getByTestId("daemon-banner").textContent).toContain("the daemon stopped");
    expect(screen.getAllByTestId("sandbox-row")).toHaveLength(4);
    act(() => navigate("/secrets"));
    expect(await screen.findByTestId("no-daemon")).toBeTruthy();
    // The settings stay, because they start and check the daemon.
    act(() => navigate("/settings/doctor"));
    expect(await screen.findByTestId("settings-doctor")).toBeTruthy();
    expect(screen.getByTestId("daemon-banner")).toBeTruthy();
  });

  it("tells the end of a job on another screen, and nothing on its own page", async () => {
    resetMock("demo", { opDelay: 40 });
    startJobs();
    startDaemonWatch();
    window.location.hash = "#/secrets";
    render(<App />);
    await screen.findByTestId("screen-secrets");
    const job = await JobService.CreateSandbox({ agent: "claude", workspace: "/home/dev/src/api", mode: "direct" as never }, "" as never);
    const toast = await screen.findByTestId("toast");
    expect(toast.dataset.kind).toBe("ok");
    expect(toast.textContent).toContain("The sandbox claude-api is ready.");
    fireEvent.click(within(toast).getByRole("button", { name: "Open the terminal" }));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/sandboxes\/sb-[0-9]+\/terminal$/));
    expect(screen.queryByTestId("toast")).toBeNull();
    expect(job?.id).toBeTruthy();
  });

  it("shows the failure of a job as a message that stays, on each screen", async () => {
    const st = resetMock("demo", { opDelay: 20 });
    st.jobError = { phase: "create", code: "internal", message: "no space left on device", hint: "Remove a sandbox." };
    startJobs();
    startDaemonWatch();
    window.location.hash = "#/templates";
    render(<App />);
    await screen.findByTestId("screen-templates");
    await JobService.CreateSandbox({ agent: "codex", workspace: "/home/dev/src/api", mode: "direct" as never }, "" as never);
    const toast = await screen.findByTestId("toast");
    expect(toast.closest("[aria-live=assertive]")).not.toBeNull();
    expect(toast.textContent).toContain("Cannot create the sandbox codex-api");
    expect(toast.textContent).toContain("no space left on device");
    expect(toast.textContent).toContain("Remove a sandbox.");
    fireEvent.click(within(toast).getByRole("button", { name: "Show the job" }));
    expect((await screen.findByTestId("job-panel")).dataset.state).toBe("failed");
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
