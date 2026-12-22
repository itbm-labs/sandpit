// The approval window against the mock services: the top item, the
// button delay, Escape, the actions of each kind and the probes.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { emit } from "../../mock/runtime.ts";
import ApprovalScreen from "./index.tsx";
import { ArmDelay } from "./model.ts";

const wait = { timeout: ArmDelay * 4 };

function renderScreen() {
  startEvents();
  return render(<ApprovalScreen params={{}} path="/approval" />);
}

async function topItem(id: string): Promise<HTMLElement> {
  await waitFor(() => expect(screen.getByTestId("approval-item").dataset.id).toBe(id), wait);
  return screen.getByTestId("approval-item");
}

async function armed(): Promise<void> {
  await waitFor(() => expect(screen.getByTestId("screen-approval").dataset.armed).toBe("true"), wait);
}

function args(method: string): unknown[][] {
  return mockCalls(method).map((c) => c.args);
}

describe("approval window", () => {
  it("shows the oldest item, and enables its buttons after the delay", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    expect(card.textContent).toContain("A sandbox asks for a connection");
    expect(within(card).getByTestId("approval-host").textContent).toBe("files.pythonhosted.org");
    expect(within(card).getByTestId("approval-port").textContent).toBe("443");
    expect(within(card).getByTestId("approval-process").textContent).toBe("pip install requests");
    expect(screen.getByTestId("approval-more").textContent).toBe("2 more items wait.");
    const allow = within(card).getByRole("button", { name: "Allow once" });
    expect((allow as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(allow);
    expect(args("ApprovalService.Answer")).toEqual([]);
    await armed();
    fireEvent.click(within(card).getByRole("button", { name: "Allow once" }));
    await topItem("alert-41");
    expect(args("ApprovalService.Answer")).toEqual([["ap-1", "allow", "once"]]);
    // The new top item has its own delay.
    expect(screen.getByTestId("screen-approval").dataset.armed).toBe("false");
  });

  it("denies the top approval with Escape, but not during the delay", async () => {
    renderScreen();
    await topItem("ap-1");
    fireEvent.keyDown(window, { key: "Escape" });
    expect(args("ApprovalService.Answer")).toEqual([]);
    await armed();
    fireEvent.keyDown(window, { key: "Escape" });
    await topItem("alert-41");
    expect(args("ApprovalService.Answer")).toEqual([["ap-1", "deny", "once"]]);
  });

  it("offers each scope of a network approval", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    expect(within(card).getAllByRole("button").map((b) => b.textContent)).toEqual([
      "Allow once",
      "Allow for this sandbox",
      "Allow always",
      "Deny",
    ]);
    expect(card.textContent).toContain("Allow always adds a rule for all sandboxes.");
    await armed();
    fireEvent.click(within(card).getByRole("button", { name: "Allow for this sandbox" }));
    await topItem("alert-41");
    expect(args("ApprovalService.Answer")).toEqual([["ap-1", "allow", "sandbox"]]);
  });

  it("dismisses an alert with Escape and opens a login page after a click", async () => {
    mockState().approvals = [];
    renderScreen();
    const alert = await topItem("alert-41");
    expect(alert.textContent).toContain("Sandpit blocked a credential");
    expect(within(alert).getByTestId("approval-service").textContent).toBe("openai");
    await armed();
    fireEvent.keyDown(window, { key: "Escape" });
    const login = await topItem("login-42");
    expect(args("ApprovalService.Dismiss")).toEqual([["alert-41"]]);
    expect(within(login).getByTestId("approval-host").textContent).toBe("claude.com");
    expect(args("ApprovalService.OpenLogin")).toEqual([]);
    await armed();
    fireEvent.click(within(login).getByRole("button", { name: "Open login page" }));
    await waitFor(() => expect(screen.getByTestId("approval-empty").textContent).toBe("No approvals wait."));
    expect(args("ApprovalService.OpenLogin")).toEqual([["login-42"]]);
  });

  it("stops the sandbox of a credential-misuse alert and opens its network tab", async () => {
    mockState().approvals = [];
    renderScreen();
    const alert = await topItem("alert-41");
    await armed();
    fireEvent.click(within(alert).getByRole("button", { name: "Open network tab" }));
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes/codex-webapp/network"));
    expect(args("AppService.ShowMain")).toEqual([["/sandboxes/codex-webapp/network"]]);
    fireEvent.click(within(screen.getByTestId("approval-item")).getByRole("button", { name: "Stop sandbox" }));
    await topItem("login-42");
    expect(args("SandboxService.Stop")).toEqual([["codex-webapp"]]);
    expect(args("ApprovalService.Dismiss")).toEqual([["alert-41"]]);
  });

  it("disables the buttons again when the window shows again", async () => {
    renderScreen();
    await topItem("ap-1");
    await armed();
    const st = mockState();
    st.queue.shown++;
    act(() => {
      emit("sandpit:approvals", {
        items: [
          { id: "ap-1", kind: "network", sandbox: "sb-7f3a9c", time: st.approvals[0].created_at, window: true, approval: st.approvals[0] },
        ],
        tray: true,
        notifications: true,
        shown: st.queue.shown,
      });
    });
    await waitFor(() => expect(screen.getByTestId("screen-approval").dataset.armed).toBe("false"));
    expect(screen.queryByTestId("approval-more")).toBeNull();
    await armed();
  });

  it("shows the error of an answer that the daemon refuses", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    await armed();
    mockState().approvals[0].state = "allowed" as never;
    fireEvent.click(within(card).getByRole("button", { name: "Deny" }));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot deny the request");
    expect(note.textContent).toContain("not found");
  });

  it("shows the probes as text", async () => {
    resetMock("xss", { opDelay: 0 });
    renderScreen();
    const card = await topItem("ap-1");
    expect(card.textContent).toContain(probes.img.slice(0, 20));
    expect(card.textContent).toContain("invoice-\uFFFDfdp.exe");
    expect(document.querySelector("img, iframe, script, svg")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });

  it("shows an empty window when nothing waits", async () => {
    resetMock("empty", { opDelay: 0 });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("approval-empty").textContent).toBe("No approvals wait."));
  });
});
