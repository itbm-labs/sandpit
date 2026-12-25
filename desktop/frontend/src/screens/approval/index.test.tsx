// The approval window against the mock services: the top item, the
// button delay, Escape, the actions of each kind and the probes.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { kitApproval } from "../../mock/data.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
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

/** buttonsOf returns the labels of the answers of a card. */
function buttonsOf(card: HTMLElement): (string | null)[] {
  return within(within(card).getByRole("group", { name: "Answer" }))
    .getAllByRole("button")
    .map((b) => b.textContent);
}

/** addNetwork adds network approvals of a sandbox to the mock. */
function addNetwork(sandbox: string, ...hosts: string[]): void {
  const st = mockState();
  hosts.forEach((host, i) =>
    st.approvals.push({
      ...st.approvals[0],
      id: `ap-${host}`,
      sandbox,
      host,
      created_at: new Date(Date.now() + i * 1000).toISOString(),
    }),
  );
}

function args(method: string): unknown[][] {
  return mockCalls(method).map((c) => c.args);
}

describe("approval window", () => {
  it("shows the oldest item, and enables its buttons after the delay", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    expect(within(card).getByRole("heading", { level: 1 }).textContent).toBe("sb-7f3a9c wants to connect to files.pythonhosted.org:443");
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

  it("takes Escape from the moment that the buttons show enabled", async () => {
    renderScreen();
    await topItem("ap-1");
    const win = screen.getByTestId("screen-approval");
    let armedSeen = false;
    // The observer runs right after the change of the page, before the
    // browser paints it.
    const observer = new MutationObserver(() => {
      if (!armedSeen && win.dataset.armed === "true") {
        armedSeen = true;
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
      }
    });
    observer.observe(win, { attributes: true });
    try {
      await topItem("alert-41");
    } finally {
      observer.disconnect();
    }
    expect(args("ApprovalService.Answer")).toEqual([["ap-1", "deny", "once"]]);
  });

  it("offers each scope of a network approval", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    expect(buttonsOf(card)).toEqual([
      "Allow once",
      "Allow for this sandbox",
      "Allow always",
      "Deny",
    ]);
    expect(card.textContent).toContain("Allow always adds a rule for all sandboxes.");
    // An allow for more than one request is not in this window, because the
    // window does not show the hosts of the other requests.
    expect(screen.queryByRole("button", { name: /Allow all/ })).toBeNull();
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

  // A click on a window with no focus gives the focus first. The window was
  // in view for longer than the delay, so the click is an answer.
  it("takes the first click on a window that has no focus", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    await armed();
    const allow = within(card).getByRole("button", { name: "Allow once" });
    fireEvent.blur(window);
    fireEvent.pointerDown(allow);
    fireEvent.focus(window);
    expect(screen.getByTestId("screen-approval").dataset.armed).toBe("true");
    fireEvent.click(allow);
    await waitFor(() => expect(args("ApprovalService.Answer")).toEqual([["ap-1", "allow", "once"]]));
  });

  it("disables the buttons again when the page becomes visible", async () => {
    renderScreen();
    await topItem("ap-1");
    await armed();
    fireEvent(document, new Event("visibilitychange"));
    expect(screen.getByTestId("screen-approval").dataset.armed).toBe("false");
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

  it("shows a kit approval with Deny focused, and sends the types to turn off", async () => {
    const st = mockState();
    st.approvals = [kitApproval(Date.now())];
    st.queue.items = [];
    renderScreen();
    const card = await topItem("ap-kit");
    expect(card.dataset.kind).toBe("kit");
    expect(within(card).getByRole("heading", { level: 1 }).textContent).toMatch(/^The kits of .+ ask for new permissions$/);
    expect(within(card).getByTestId("approval-kits").textContent).toBe("Node tools + Docker engine");
    expect(within(card).getByTestId("approval-references").textContent).toBe("ghcr.io/acme/kits/node-tools:1.4\nghcr.io/acme/kits/docker:2");
    expect(within(card).getAllByTestId("kit-widening").length).toBe(3);
    expect(within(card).getAllByTestId("kit-kept-volume")[0].textContent).toBe("Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)");
    expect(buttonsOf(card)).toEqual(["Deny", "Allow once", "Always for these kits"]);
    expect((within(card).getByTestId("kit-optional") as HTMLFieldSetElement).disabled).toBe(true);
    await armed();
    await waitFor(() => expect(document.activeElement).toBe(within(card).getByRole("button", { name: "Deny" })));
    fireEvent.click(within(card).getByTestId("kit-optional-box"));
    fireEvent.click(within(card).getByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(screen.getByTestId("approval-empty")).toBeTruthy());
    expect(args("ApprovalService.AnswerKit")).toEqual([["ap-kit", "allow", "once", ["com.docker.sandbox/port@1"]]]);
    expect(args("ApprovalService.Answer")).toEqual([]);
  });

  it("stores a grant with Always, and denies a kit approval with Escape", async () => {
    const st = mockState();
    st.approvals = [kitApproval(Date.now(), { id: "ap-k1" }), kitApproval(Date.now() + 1000, { id: "ap-k2" })];
    st.queue.items = [];
    renderScreen();
    const card = await topItem("ap-k1");
    await armed();
    fireEvent.click(within(card).getByRole("button", { name: "Always for these kits" }));
    await topItem("ap-k2");
    await armed();
    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(screen.getByTestId("approval-empty")).toBeTruthy());
    expect(args("ApprovalService.AnswerKit")).toEqual([
      ["ap-k1", "allow", "always", []],
      ["ap-k2", "deny", "once", []],
    ]);
  });

  it("shows the probes of a kit approval as text", async () => {
    const st = mockState();
    st.approvals = [kitApproval(Date.now(), { xss: true })];
    st.queue.items = [];
    renderScreen();
    const card = await topItem("ap-kit");
    expect(card.textContent).toContain(probes.iframe.slice(0, 20));
    expect(card.textContent).toContain("invoice-\uFFFDfdp.exe");
    expect(document.querySelector("img, iframe, script, svg, a, object, embed")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });

  it("folds the details that the headline has, and shows the time that is left", async () => {
    mockState().approvals[0].expires_at = new Date(Date.now() + 9_000).toISOString();
    renderScreen();
    const card = await topItem("ap-1");
    const more = within(card).getByTestId("approval-details") as HTMLDetailsElement;
    expect(more.open).toBe(false);
    expect(within(more).getByTestId("approval-host").textContent).toBe("files.pythonhosted.org");
    expect(more.contains(within(card).getByTestId("approval-process"))).toBe(false);
    expect(card.textContent).toContain("With no answer, Sandpit denies the request in");
    const time = within(card).getByTestId("approval-countdown");
    expect(time.textContent).toMatch(/^[89] s$/);
    expect(time.className).toContain("soon");
  });

  it("denies all requests of the sandbox at the top, and only these", async () => {
    addNetwork("sb-7f3a9c", "a.example", "b.example");
    addNetwork("codex-webapp", "c.example");
    renderScreen();
    await topItem("ap-1");
    const deny = screen.getByRole("button", { name: "Deny all 3" }) as HTMLButtonElement;
    expect(deny.disabled).toBe(true);
    await armed();
    fireEvent.click(deny);
    await topItem("alert-41");
    expect(args("ApprovalService.Answer").sort()).toEqual([
      ["ap-1", "deny", "once"],
      ["ap-a.example", "deny", "once"],
      ["ap-b.example", "deny", "once"],
    ]);
    // One approval of codex-webapp is left: its own Deny is enough.
    expect(screen.queryByTestId("approval-deny-all")).toBeNull();
  });

  it("keeps its buttons enabled while more requests come, and says when the daemon keeps no more", async () => {
    renderScreen();
    const card = await topItem("ap-1");
    await armed();
    addNetwork("sb-7f3a9c", "a.example", "b.example", "c.example", "d.example");
    act(() => sendEvents([{ type: "approval.requested", sandbox: "sb-7f3a9c", data: { id: "ap-a.example" } }]));
    expect((await screen.findByTestId("approval-limit")).textContent).toBe("Sandpit denies more requests of this sandbox until you answer.");
    expect(screen.getByTestId("screen-approval").dataset.armed).toBe("true");
    expect((within(card).getByRole("button", { name: "Allow once" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("shows all items in the main window", async () => {
    renderScreen();
    await topItem("ap-1");
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    await waitFor(() => expect(args("AppService.ShowMain")).toEqual([["/approvals"]]));
  });

  it("asks for the height of its content, for a new item and for the details, but not for an item that waits", async () => {
    const heights = { body: 100, content: 160 };
    const body = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (this: HTMLElement) {
      return this.className === "approval-body" ? heights.body : 0;
    });
    const content = vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
      return this.className === "approval-content" ? heights.content : 0;
    });
    try {
      renderScreen();
      const card = await topItem("ap-1");
      const view = window.innerHeight;
      expect(args("ApprovalService.FitWindow")).toEqual([[view + 60, view]]);
      addNetwork("sb-7f3a9c", "a.example");
      act(() => sendEvents([{ type: "approval.requested", sandbox: "sb-7f3a9c", data: { id: "ap-a.example" } }]));
      await screen.findByTestId("approval-deny-all");
      expect(args("ApprovalService.FitWindow")).toHaveLength(1);
      // The user opens the details. The content is higher.
      heights.content = 240;
      const more = within(card).getByTestId("approval-details") as HTMLDetailsElement;
      more.open = true;
      fireEvent(more, new Event("toggle"));
      await waitFor(() => expect(args("ApprovalService.FitWindow")).toHaveLength(2));
      expect(args("ApprovalService.FitWindow")[1]).toEqual([view + 140, view]);
    } finally {
      body.mockRestore();
      content.mockRestore();
    }
  });
});
