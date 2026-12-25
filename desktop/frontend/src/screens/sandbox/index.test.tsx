// The Sandbox detail screen against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { startJobs } from "../../lib/jobs.ts";
import { type api, JobService } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { FakeFitAddon, FakeSearchAddon, FakeTerminal } from "../../mock/xterm.ts";
import type { Params } from "../../lib/router.ts";
import SandboxScreen from "./index.tsx";

vi.mock("@xterm/xterm", () => ({ Terminal: FakeTerminal }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: FakeFitAddon }));
vi.mock("@xterm/addon-search", () => ({ SearchAddon: FakeSearchAddon }));

function renderScreen(params: Params) {
  const path = `/sandboxes/${params.id ?? ""}${params.tab ? `/${params.tab}` : ""}`;
  return render(<SandboxScreen params={params} path={path} />);
}

async function loaded() {
  await waitFor(() => expect(screen.getByTestId("sandbox-tabs")).toBeTruthy());
}

function tabNames(): string[] {
  return within(screen.getByTestId("sandbox-tabs"))
    .getAllByRole("link")
    .map((a) => a.textContent ?? "");
}

describe("Sandbox screen", () => {
  it("shows the name, the state and the tabs of a sandbox", async () => {
    renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("claude-sandpit");
    expect(screen.getByTestId("sandbox-subtitle").textContent).toContain("Running");
    expect(tabNames()).toEqual(["Terminal", "Overview", "Display", "Network", "Checkpoints", "Logs", "Settings"]);
    const settings = screen.getByTestId("tab-settings");
    expect(settings.getAttribute("aria-current")).toBe("page");
    expect(settings.getAttribute("href")).toBe("#/sandboxes/sb-7f3a9c/settings");
    expect(screen.getByTestId("settings-tab")).toBeTruthy();
  });

  it("shows the progress while a job makes the sandbox, and then the terminal", async () => {
    const st = resetMock("demo", { opDelay: 0 });
    st.jobHold = "create";
    startEvents();
    startJobs();
    const job = await JobService.CreateSandbox({ agent: "claude", workspace: "/home/dev/src/api", mode: "direct" as api.WorkspaceMode }, "" as never);
    const id = job?.sandbox ?? "";
    renderScreen({ id });
    const panel = await screen.findByTestId("job-panel");
    expect(panel.dataset.phase).toBe("create");
    expect(screen.getByTestId("sandbox-subtitle").textContent).toContain("Creating");
    expect(screen.queryByTestId("sandbox-tabs")).toBeNull();
    expect(within(panel).getByRole("button", { name: "Cancel" })).toBeTruthy();
    st.jobHold = "";
    await loaded();
    expect(screen.queryByTestId("job-panel")).toBeNull();
    expect(screen.getByTestId("terminal-tab")).toBeTruthy();
    await waitFor(() => expect(screen.getByTestId("sandbox-subtitle").textContent).toContain("Running"));
    expect(screen.queryByTestId("terminal-stopped")).toBeNull();
  });

  it("tells that the terminal waits for a sandbox that another program makes", async () => {
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512")!;
    sb.state = "creating" as api.SandboxState;
    renderScreen({ id: sb.id });
    await loaded();
    expect((await screen.findByTestId("terminal-waits")).textContent).toContain("Sandpit makes the sandbox. The terminal opens when the sandbox runs.");
    expect(screen.queryByTestId("terminal-stopped")).toBeNull();
  });

  it("shows the Changes tab with the number of changes for a sandbox in review mode", async () => {
    renderScreen({ id: "sb-2b81d0", tab: "diff" });
    await loaded();
    expect(tabNames()).toEqual(["Terminal", "Overview", "Network", "Changes5", "Checkpoints", "Logs", "Settings"]);
    await waitFor(() => expect(screen.getAllByTestId("change-row").length).toBe(8));
  });

  it("takes the name of the sandbox in the route, and links the tabs with its ID", async () => {
    renderScreen({ id: "codex-webapp", tab: "network" });
    await loaded();
    expect(screen.getByTestId("tab-network").getAttribute("href")).toBe("#/sandboxes/sb-2b81d0/network");
    await waitFor(() => expect(mockCalls("NetworkService.Log").length).toBe(1));
    expect(mockCalls("NetworkService.Log")[0].args).toEqual([{ sandbox: "sb-2b81d0", limit: 200 }]);
  });

  it("shows the reason of a sandbox in the error state, and starts it again", async () => {
    const sb = mockState().sandboxes.find((s) => s.id === "sb-7f3a9c")!;
    sb.state = "error" as api.SandboxState;
    sb.error = "the guest did not answer in 60 s";
    renderScreen({ id: sb.id, tab: "overview" });
    await loaded();
    const note = await screen.findByTestId("sandbox-failed");
    expect(note.getAttribute("role")).toBe("alert");
    expect(note.textContent).toContain("the guest did not answer in 60 s");
    expect(note.textContent).toContain("Start the sandbox again.");
    fireEvent.click(screen.getByTestId("header-start"));
    await waitFor(() => expect(screen.queryByTestId("sandbox-failed")).toBeNull());
  });

  it("tells that the sandbox is not there", async () => {
    renderScreen({ id: "sb-gone" });
    await waitFor(() => expect(screen.getByTestId("sandbox-gone")).toBeTruthy());
    expect(screen.queryByTestId("sandbox-tabs")).toBeNull();
  });

  it("tells that a tab is not known", async () => {
    renderScreen({ id: "sb-7f3a9c", tab: "files" });
    await loaded();
    expect(screen.getByTestId("unknown-tab")).toBeTruthy();
  });

  it("explains the Changes view of a sandbox that is not in review mode", async () => {
    renderScreen({ id: "sb-7f3a9c", tab: "diff" });
    await loaded();
    expect(screen.getByTestId("diff-not-review")).toBeTruthy();
    expect(mockCalls("SandboxService.Diff")).toEqual([]);
  });

  it("names the command for the changes of a clone", async () => {
    renderScreen({ id: "sb-c4e512", tab: "diff" });
    await loaded();
    expect(screen.getByTestId("diff-not-review").textContent).toContain("run sandpit diff gemini-docs in a terminal");
  });

  it("opens the terminal by default and keeps it when another tab shows", async () => {
    FakeTerminal.all = [];
    const view = renderScreen({ id: "sb-7f3a9c" });
    await loaded();
    expect(screen.getByTestId("terminal-tab")).toBeTruthy();
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(1));
    view.rerender(<SandboxScreen params={{ id: "sb-7f3a9c", tab: "network" }} path="/sandboxes/sb-7f3a9c/network" />);
    await waitFor(() => expect(screen.getByTestId("network-tab")).toBeTruthy());
    expect(screen.getByTestId("terminal-tab").closest("[hidden]")).not.toBeNull();
    expect(FakeTerminal.all.length).toBe(1);
    expect(mockCalls("TerminalService.Open").length).toBe(1);
    expect(mockCalls("TerminalService.Close")).toEqual([]);
  });

  it("stops and starts the sandbox from the header", async () => {
    renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    fireEvent.click(screen.getByTestId("header-stop"));
    await waitFor(() => expect(screen.getByTestId("header-start")).toBeTruthy());
    expect(mockCalls("SandboxService.Stop").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
    fireEvent.click(screen.getByTestId("header-start"));
    await waitFor(() => expect(screen.getByTestId("header-stop")).toBeTruthy());
    expect(mockCalls("SandboxService.Start").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
    expect(mockCalls("SandboxService.Wait").length).toBe(2);
  });

  it("removes the sandbox after the user agrees, then opens the list", async () => {
    window.location.hash = "#/sandboxes/sb-7f3a9c/settings";
    renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    fireEvent.click(screen.getByTestId("settings-remove"));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("claude-sandpit");
    expect(dialog.textContent).toContain("Sandpit stops it first");
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes"));
    expect(mockCalls("SandboxService.Remove").map((c) => c.args)).toEqual([["sb-7f3a9c", true]]);
  });

  it("shows the error when a stop fails", async () => {
    renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    mockState().daemonUp = false;
    fireEvent.click(screen.getByTestId("header-stop"));
    await waitFor(() => expect(screen.getAllByTestId("error-note").some((e) => e.textContent?.includes("Cannot stop the sandbox"))).toBe(true));
  });

  it("loads the sandbox again after an event about it", async () => {
    startEvents();
    renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    const before = mockCalls("SandboxService.Get").length;
    mockState().sandboxes[0].state = "stopped" as never;
    act(() => sendEvents([{ type: "sandbox.state", sandbox: "claude-sandpit", data: { state: "stopped" } }]));
    await waitFor(() => expect(screen.getByTestId("header-start")).toBeTruthy());
    expect(mockCalls("SandboxService.Get").length).toBeGreaterThan(before);
  });

  it("hides the Changes tab when the daemon has no review API", async () => {
    registerMethod(`${servicesPkg}.SandboxService.Diff`, () => {
      throw new MockError("not_implemented", "review mode comes in a later version");
    });
    renderScreen({ id: "sb-2b81d0", tab: "diff" });
    await waitFor(() => expect(screen.getByTestId("diff-unsupported")).toBeTruthy());
    expect(tabNames()).toEqual(["Terminal", "Overview", "Network", "Checkpoints", "Logs", "Settings"]);
  });

  it("shows the name of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen({ id: "sb-7f3a9c", tab: "settings" });
    await loaded();
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe(probes.img);
    expect(document.title).toBe(`${probes.img} - Sandpit`);
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
  });
});
