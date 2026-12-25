// The Approvals view of the main window against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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

/** armed waits until the buttons of all cards are enabled. */
async function armed(): Promise<void> {
  await waitFor(() => {
    const cards = screen.getAllByTestId("approval-item");
    expect(cards.map((el) => el.dataset.armed)).toEqual(cards.map(() => "true"));
  }, wait);
}

/** pressArmed clicks a button of a whole sandbox. Its delay is not the
 * delay of the cards, so it can be off for a moment after armed. */
async function pressArmed(find: () => HTMLElement): Promise<void> {
  await waitFor(() => expect((find() as HTMLButtonElement).disabled).toBe(false), wait);
  fireEvent.click(find());
}

function card(id: string): HTMLElement {
  const el = screen.getAllByTestId("approval-item").find((c) => c.dataset.id === id);
  expect(el, id).toBeTruthy();
  return el as HTMLElement;
}

/** add puts a network approval into the mock, newer than the ones before. */
function add(id: string, sandbox: string, host = `${id}.example`): void {
  const st = mockState();
  st.approvals.push({ ...st.approvals[0], id, sandbox, host, state: "pending" as never, created_at: new Date(Date.now() + st.approvals.length * 1000).toISOString() });
}

function changed(): void {
  act(() => sendEvents([{ type: "approval.requested", sandbox: "", data: {} }]));
}

function answers(): unknown[][] {
  return mockCalls("ApprovalService.Answer").map((c) => c.args);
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
    // The new item is next to the other item of its sandbox.
    expect(list.map((el) => el.dataset.id)).toEqual(["ap-1", "ap-9", "alert-41", "login-42"]);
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
    const found = list.find((el) => el.dataset.kind === "kit");
    expect(found).toBeTruthy();
    const kit = found as HTMLElement;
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

  it("puts the items of a sandbox together, with a link to the sandbox", async () => {
    add("ap-2", "codex-webapp");
    add("ap-3", "sb-7f3a9c");
    renderScreen();
    await items(5);
    const groups = screen.getAllByTestId("approval-group");
    expect(groups.map((g) => g.dataset.sandbox)).toEqual(["sb-7f3a9c", "codex-webapp", "claude-sandpit"].slice(0, groups.length));
    expect(within(groups[0]).getAllByTestId("approval-item").map((el) => el.dataset.id)).toEqual(["ap-1", "ap-3"]);
    const link = within(within(groups[0]).getByRole("heading", { level: 2 })).getByRole("link", { name: "sb-7f3a9c" });
    expect(link.getAttribute("href")).toBe("#/sandboxes/sb-7f3a9c");
  });

  it("arms each card on its own", async () => {
    add("ap-2", "sb-7f3a9c");
    renderScreen();
    await items(4);
    await armed();
    // A new item of the first sandbox goes after ap-2 and moves the cards of
    // the other sandboxes. The cards before it stay enabled.
    add("ap-3", "sb-7f3a9c");
    changed();
    await items(5);
    expect(card("ap-1").dataset.armed).toBe("true");
    expect(card("ap-2").dataset.armed).toBe("true");
    expect(card("ap-3").dataset.armed).toBe("false");
    expect(card("alert-41").dataset.armed).toBe("false");
    await armed();
    // The next card takes the place of the card that goes away.
    fireEvent.click(within(card("ap-1")).getByRole("button", { name: "Deny" }));
    await items(4);
    expect(card("ap-2").dataset.armed).toBe("false");
    fireEvent.click(within(card("ap-2")).getByRole("button", { name: "Allow once" }));
    expect(answers()).toEqual([["ap-1", "deny", "once"]]);
    await armed();
  });

  it("takes the first click on a window that has no focus", async () => {
    renderScreen();
    await items(3);
    await armed();
    fireEvent.blur(window);
    fireEvent.focus(window);
    fireEvent.click(within(card("ap-1")).getByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(answers()).toEqual([["ap-1", "allow", "once"]]));
  });

  it("takes an answer while the answer of another card runs", async () => {
    add("ap-2", "sb-7f3a9c");
    renderScreen();
    await items(4);
    await armed();
    fireEvent.click(within(card("ap-1")).getByRole("button", { name: "Allow once" }));
    fireEvent.click(within(card("ap-1")).getByRole("button", { name: "Deny" }));
    fireEvent.click(within(card("ap-2")).getByRole("button", { name: "Deny" }));
    await items(2);
    expect(answers()).toEqual([
      ["ap-1", "allow", "once"],
      ["ap-2", "deny", "once"],
    ]);
  });

  it("keeps the order of the groups after an answer", async () => {
    add("ap-3", "sb-7f3a9c");
    renderScreen();
    await items(4);
    const order = () => screen.getAllByTestId("approval-group").map((g) => g.dataset.sandbox);
    const before = order();
    await armed();
    fireEvent.click(within(card("ap-1")).getByRole("button", { name: "Deny" }));
    await items(3);
    // ap-3 is newer than the alert of the next group.
    expect(order()).toEqual(before);
  });

  it("denies and allows all requests of one sandbox", async () => {
    add("ap-2", "sb-7f3a9c");
    add("ap-3", "sb-7f3a9c");
    add("ap-4", "codex-webapp");
    add("ap-5", "codex-webapp");
    renderScreen();
    await items(7);
    const group = (name: string) => screen.getAllByTestId("approval-group").find((g) => g.dataset.sandbox === name) as HTMLElement;
    const allow = within(group("sb-7f3a9c")).getByRole("button", { name: "Allow all 3 connections for this sandbox" }) as HTMLButtonElement;
    expect(allow.disabled).toBe(true);
    await armed();
    await pressArmed(() => allow);
    await items(4);
    expect(answers().sort()).toEqual([
      ["ap-1", "allow", "sandbox"],
      ["ap-2", "allow", "sandbox"],
      ["ap-3", "allow", "sandbox"],
    ]);
    await armed();
    await pressArmed(() => within(group("codex-webapp")).getByRole("button", { name: "Deny all 2" }));
    await items(2);
    expect(answers().slice(3).sort()).toEqual([
      ["ap-4", "deny", "once"],
      ["ap-5", "deny", "once"],
    ]);
  });

  it("disables Allow all for a moment when a new host joins the list", async () => {
    add("ap-2", "sb-7f3a9c");
    renderScreen();
    await items(4);
    await armed();
    const button = (name: RegExp) => screen.getByRole("button", { name }) as HTMLButtonElement;
    await waitFor(() => expect([button(/^Allow all 2/).disabled, button(/^Deny all 2/).disabled]).toEqual([false, false]), wait);
    add("ap-3", "sb-7f3a9c");
    changed();
    await items(5);
    expect(button(/^Allow all 3/).disabled).toBe(true);
    expect(button(/^Deny all 3/).disabled).toBe(false);
    await waitFor(() => expect(button(/^Allow all 3/).disabled).toBe(false), wait);
  });

  it("says how many answers of an Allow all failed, but a request that ended is denied already", async () => {
    add("ap-2", "sb-7f3a9c");
    add("ap-3", "sb-7f3a9c");
    renderScreen();
    await items(5);
    await armed();
    const st = mockState();
    const end = (id: string) => {
      const a = st.approvals.find((x) => x.id === id);
      if (a) {
        a.state = "expired" as never;
      }
    };
    end("ap-1");
    await pressArmed(() => screen.getByRole("button", { name: /^Allow all 3/ }));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot allow 1 of 3 requests");
    await items(2);

    add("ap-4", "sb-7f3a9c");
    add("ap-5", "sb-7f3a9c");
    changed();
    await items(4);
    await armed();
    end("ap-4");
    await pressArmed(() => screen.getByRole("button", { name: "Deny all 2" }));
    await items(2);
    expect(screen.queryByTestId("error-note")).toBeNull();
  });

  it("says when the daemon keeps no more requests of a sandbox", async () => {
    for (const id of ["ap-2", "ap-3", "ap-4"]) {
      add(id, "sb-7f3a9c");
    }
    renderScreen();
    await items(6);
    expect(screen.queryByTestId("approvals-limit")).toBeNull();
    add("ap-5", "sb-7f3a9c");
    changed();
    const note = await screen.findByTestId("approvals-limit");
    expect(note.textContent).toContain("Sandpit keeps no more than 5 for each sandbox, and denies each new request until you answer.");
    expect(within(note).getByRole("link", { name: "network tab" }).getAttribute("href")).toBe("#/sandboxes/sb-7f3a9c/network");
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
