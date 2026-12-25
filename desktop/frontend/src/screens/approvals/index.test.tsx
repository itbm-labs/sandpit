// The Approvals view of the main window against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { sendEvents, mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { kitApproval } from "../../mock/data.ts";
import { startEvents } from "../../lib/events.ts";
import { probes } from "../../mock/probes.ts";
import { ArmDelay } from "../approval/model.ts";
import ApprovalsScreen, { summaryOf } from "./index.tsx";

const wait = { timeout: ArmDelay * 4 };

function renderScreen() {
  startEvents();
  return render(<ApprovalsScreen params={{}} path="/approvals" />);
}

async function items(n: number): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.queryAllByTestId("approval-item").length).toBe(n), wait);
  return screen.queryAllByTestId("approval-item");
}

async function armed(): Promise<void> {
  await waitFor(() => expect(document.querySelector(".approval-list")?.getAttribute("data-armed")).toBe("true"), wait);
}

describe("Approvals view", () => {
  it("lists all items, oldest first", async () => {
    renderScreen();
    const list = await items(3);
    expect(list.map((el) => el.dataset.id)).toEqual(["ap-1", "alert-41", "login-42"]);
    expect(screen.getByText("1 approval waits. 2 alerts or login pages.")).toBeTruthy();
    expect(screen.queryByTestId("no-tray-note")).toBeNull();
  });

  it("answers an approval after the delay, and the list follows", async () => {
    renderScreen();
    const [first] = await items(3);
    const allow = within(first).getByRole("button", { name: "Allow for this sandbox" }) as HTMLButtonElement;
    expect(allow.disabled).toBe(true);
    await armed();
    fireEvent.click(allow);
    await items(2);
    expect(mockCalls("ApprovalService.Answer").map((c) => c.args)).toEqual([["ap-1", "allow", "sandbox"]]);
    expect(screen.getByText("No approvals wait. 2 alerts or login pages.")).toBeTruthy();
  });

  it("loads the queue again after an approval event", async () => {
    renderScreen();
    await items(3);
    const st = mockState();
    st.approvals.push({ ...st.approvals[0], id: "ap-9", created_at: new Date().toISOString() });
    sendEvents([{ type: "approval.requested", sandbox: "sb-7f3a9c", data: { id: "ap-9" } }]);
    const list = await items(4);
    expect(list[list.length - 1].dataset.id).toBe("ap-9");
  });

  it("opens the network tab of the sandbox of an alert", async () => {
    renderScreen();
    const list = await items(3);
    await armed();
    fireEvent.click(within(list[1]).getByRole("button", { name: "Open network tab" }));
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes/codex-webapp/network"));
  });

  it("shows a kit approval with its permissions and answers it", async () => {
    mockState().approvals.push(kitApproval(Date.now()));
    renderScreen();
    const list = await items(4);
    expect(screen.getByText("2 approvals wait. 2 alerts or login pages.")).toBeTruthy();
    const card = list.find((el) => el.dataset.kind === "kit");
    expect(card).toBeTruthy();
    const kit = card as HTMLElement;
    expect(within(kit).getAllByTestId("kit-widening")).toHaveLength(3);
    expect(within(kit).getAllByTestId("kit-kept-volume")[0].textContent).toBe(
      "Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)",
    );
    await armed();
    fireEvent.click(within(kit).getByTestId("kit-optional-box"));
    fireEvent.click(within(kit).getByRole("button", { name: "Allow once" }));
    await items(3);
    expect(mockCalls("ApprovalService.AnswerKit").map((c) => c.args)).toEqual([
      ["ap-kit", "allow", "once", ["com.docker.sandbox/port@1"]],
    ]);
  });

  it("shows a note when the desktop has no tray icon", async () => {
    mockState().queue.tray = false;
    renderScreen();
    const note = await screen.findByTestId("no-tray-note");
    expect(note.textContent).toContain("no tray icon");
    expect(note.textContent).toContain("and in notifications");
  });

  it("shows the empty state", async () => {
    resetMock("empty", { opDelay: 0 });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("approvals-empty")).toBeTruthy());
  });

  it("says that approvals are off, and turns them on", async () => {
    resetMock("empty", { opDelay: 0 });
    mockState().policy.approvals = { enabled: false, timeout_seconds: 45 };
    renderScreen();
    const off = await screen.findByTestId("approvals-off");
    expect(off.textContent).toContain("Approvals are off");
    expect(off.textContent).toContain("it does not ask you");
    expect(screen.queryByTestId("approvals-empty")).toBeNull();
    expect(screen.getByText("Approvals are off.")).toBeTruthy();
    fireEvent.click(within(off).getByRole("button", { name: "Turn on approvals" }));
    await waitFor(() => expect(screen.queryByTestId("approvals-off")).toBeNull());
    expect(screen.getByTestId("approvals-empty")).toBeTruthy();
    // The time to answer of the settings stays.
    expect(mockCalls("NetworkService.SetApprovals").map((c) => c.args)).toEqual([[true, 45]]);
  });

  it("shows why the approvals do not turn on", async () => {
    mockState().policy.approvals = { enabled: false, timeout_seconds: 60 };
    renderScreen();
    const off = await screen.findByTestId("approvals-off");
    mockState().daemonUp = false;
    fireEvent.click(within(off).getByRole("button", { name: "Turn on approvals" }));
    await waitFor(() => expect(within(off).getByTestId("error-note").textContent).toContain("Cannot turn on the approvals"));
    expect((within(off).getByRole("button", { name: "Turn on approvals" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("offers no button when the organisation policy turns the approvals off", async () => {
    resetMock("org", { opDelay: 0 });
    mockState().orgPolicy.approvals = "off" as never;
    renderScreen();
    const off = await screen.findByTestId("approvals-off");
    expect(off.textContent).toContain("The organisation policy turns the approvals off.");
    expect(within(off).queryByRole("button")).toBeNull();
  });

  it("shows the probes as text", async () => {
    resetMock("xss", { opDelay: 0 });
    renderScreen();
    const list = await items(5);
    const text = list.map((el) => el.textContent).join("\n");
    expect(text).toContain(probes.img.slice(0, 20));
    expect(text).toContain(probes.iframe.slice(0, 20));
    // The browser request offers no "Allow always".
    const browser = list.find((el) => el.dataset.kind === "browser");
    expect(browser && within(browser).queryByRole("button", { name: "Allow always" })).toBeNull();
    expect(document.querySelector("img, iframe, script, svg")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });

  it("writes the summary", () => {
    expect(summaryOf(0, 0)).toBe("No approvals wait.");
    expect(summaryOf(3, 1)).toBe("3 approvals wait. 1 alert or login page.");
  });
});
