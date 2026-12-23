// The Display tab against the mock services and the mock display stream.
// noVNC needs a canvas, which jsdom does not have, so a fake RFB client
// takes its place here. The fake drives the real DisplayChannel. The
// Playwright test (e2e/display.spec.ts) uses the real noVNC.

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { DisplayChannel } from "../../lib/display.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes, probeText } from "../../mock/probes.ts";
import { DisplayTab } from "./DisplayTab.tsx";

const novnc = vi.hoisted(() => {
  class FakeRFB extends EventTarget {
    static all: FakeRFB[] = [];
    target: HTMLElement;
    channel: unknown;
    options: unknown;
    scaleViewport = false;
    resizeSession = true;
    clipViewport = true;
    focusOnClick = false;
    viewOnly = false;
    background = "";
    keys: Array<[number, string | null, boolean | undefined]> = [];
    ctrlAltDel = 0;
    focused = 0;
    disconnected = 0;
    constructor(target: HTMLElement, channel: unknown, options: unknown) {
      super();
      this.target = target;
      this.channel = channel;
      this.options = options;
      FakeRFB.all.push(this);
      const ch = channel as { onopen: (() => void) | null; onclose: (() => void) | null };
      // As noVNC: the client is connected when the channel opens.
      ch.onopen = () => {
        this.dispatchEvent(new CustomEvent("connect"));
        this.dispatchEvent(new CustomEvent("desktopname", { detail: { name: "claude-sandpit:99 (sandpit)" } }));
      };
      ch.onclose = () => this.dispatchEvent(new CustomEvent("disconnect", { detail: { clean: false } }));
    }
    sendKey(keysym: number, code: string | null, down?: boolean) {
      this.keys.push([keysym, code, down]);
    }
    sendCtrlAltDel() {
      this.ctrlAltDel++;
    }
    focus() {
      this.focused++;
    }
    blur() {}
    disconnect() {
      this.disconnected++;
      (this.channel as { close: () => void }).close();
    }
    name(n: string) {
      this.dispatchEvent(new CustomEvent("desktopname", { detail: { name: n } }));
    }
  }
  return { FakeRFB };
});

vi.mock("@novnc/novnc", () => ({ default: novnc.FakeRFB }));

function sandbox(id = "sb-7f3a9c"): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return sb;
}

function renderTab(sb = sandbox(), onStart = () => undefined) {
  return render(<DisplayTab sandbox={sb} busy={false} onStart={onStart} />);
}

function rfb() {
  const r = novnc.FakeRFB.all.at(-1);
  if (!r) {
    throw new Error("no RFB client");
  }
  return r;
}

async function connected() {
  await waitFor(() => expect(screen.getByTestId("display-status").getAttribute("data-state")).toBe("connected"));
}

describe("Display tab", () => {
  it("connects noVNC to the display through the display stream", async () => {
    novnc.FakeRFB.all.length = 0;
    renderTab();
    await connected();
    expect(screen.getByTestId("display-status").textContent).toBe("Connected to the display.");
    expect(screen.getByTestId("display-size").textContent).toBe("1280 × 800");
    expect(screen.getByTestId("display-name").textContent).toBe("Desktop: claude-sandpit:99 (sandpit)");
    expect(novnc.FakeRFB.all.length).toBe(1);
    const r = rfb();
    expect(r.channel).toBeInstanceOf(DisplayChannel);
    expect(r.target).toBe(screen.getByTestId("display-screen"));
    expect(r.options).toEqual({ shared: true });
    expect(r.scaleViewport).toBe(true);
    expect(r.resizeSession).toBe(false);
    expect(r.clipViewport).toBe(false);
    expect(r.focusOnClick).toBe(true);
    expect(mockCalls("DisplayService.Open").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
    const ids = Object.keys(mockState().displays);
    expect(ids.length).toBe(1);
    expect(mockState().displays[ids[0]].claimed).toBe(true);
  });

  it("toggles scale to fit", async () => {
    renderTab();
    await connected();
    const box = screen.getByTestId("display-scale") as HTMLInputElement;
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    expect(rfb().scaleViewport).toBe(false);
    expect(screen.getByTestId("display-screen").getAttribute("data-scale")).toBe("full");
    fireEvent.click(box);
    expect(rfb().scaleViewport).toBe(true);
    expect(screen.getByTestId("display-screen").getAttribute("data-scale")).toBe("fit");
  });

  it("sends Ctrl+Alt+Del", async () => {
    renderTab();
    expect((screen.getByTestId("display-cad") as HTMLButtonElement).disabled).toBe(true);
    await connected();
    fireEvent.click(screen.getByTestId("display-cad"));
    expect(rfb().ctrlAltDel).toBe(1);
  });

  it("types a text into the sandbox with key events", async () => {
    renderTab();
    await connected();
    const button = screen.getByTestId("display-type") as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    fireEvent.change(screen.getByTestId("display-text"), { target: { value: "hé\r\n€\u001b" } });
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    expect(rfb().keys).toEqual([
      [0x68, null, undefined],
      [0xe9, null, undefined],
      [0xff0d, null, undefined],
      [0x010020ac, null, undefined],
    ]);
    expect(screen.getByTestId("display-typed").textContent).toBe("Typed 4 characters into the sandbox. Left out 1 control character.");
    fireEvent.change(screen.getByTestId("display-text"), { target: { value: "a" } });
    expect(screen.queryByTestId("display-typed")).toBeNull();
    fireEvent.click(button);
    expect(screen.getByTestId("display-typed").textContent).toBe("Typed 1 character into the sandbox.");
  });

  it("refuses a text that is too long", async () => {
    renderTab();
    await connected();
    fireEvent.change(screen.getByTestId("display-text"), { target: { value: "x".repeat(2003) } });
    expect(screen.getByTestId("display-text-long").textContent).toBe("The text has 2003 characters. Remove 3.");
    expect((screen.getByTestId("display-type") as HTMLButtonElement).disabled).toBe(true);
  });

  it("disconnects and connects again", async () => {
    novnc.FakeRFB.all.length = 0;
    renderTab();
    await connected();
    const first = rfb();
    const id = Object.keys(mockState().displays)[0];
    fireEvent.click(screen.getByTestId("display-disconnect"));
    expect(first.disconnected).toBe(1);
    await waitFor(() => expect(mockCalls("DisplayService.Close").map((c) => c.args)).toEqual([[id]]));
    expect(screen.getByTestId("display-status").getAttribute("data-state")).toBe("closed");
    expect(screen.getByTestId("display-connect").textContent).toBe("Connect again");
    await waitFor(() => expect(Object.keys(mockState().displays)).toEqual([]));
    fireEvent.click(screen.getByTestId("display-connect"));
    await connected();
    expect(novnc.FakeRFB.all.length).toBe(2);
  });

  it("closes the display when the tab goes away", async () => {
    const { unmount } = renderTab();
    await connected();
    const r = rfb();
    unmount();
    expect(r.disconnected).toBe(1);
    await waitFor(() => expect(mockCalls("DisplayService.Close").length).toBe(1));
    await waitFor(() => expect(Object.keys(mockState().displays)).toEqual([]));
  });

  it("shows the error of the app when the display stream fails", async () => {
    renderTab();
    await connected();
    const ch = rfb().channel as DisplayChannel;
    // The error frame of the app, through the channel.
    act(() => {
      (ch as unknown as { _fail(m: string): void })._fail("The display connection failed: the VNC server ended the connection.");
    });
    await waitFor(() => expect(screen.getByTestId("display-status").getAttribute("data-state")).toBe("failed"));
    expect(screen.getByRole("alert").textContent).toContain("The display connection failed: the VNC server ended the connection.");
    expect(screen.getByTestId("display-connect").textContent).toBe("Connect again");
  });

  it("keeps the reason of the VNC server when noVNC ends the connection", async () => {
    renderTab();
    await connected();
    const r = rfb();
    act(() => {
      r.dispatchEvent(new CustomEvent("securityfailure", { detail: { status: 1, reason: "no <b>access</b>\u202e" } }));
      // noVNC ends the connection after the event.
      r.disconnect();
    });
    await waitFor(() => expect(screen.getByTestId("display-status").getAttribute("data-state")).toBe("failed"));
    // The disconnect event of noVNC comes later, and keeps the reason.
    await waitFor(() => expect((r.channel as DisplayChannel).readyState).toBe(3));
    await act(async () => {});
    const alert = screen.getByRole("alert").textContent ?? "";
    expect(alert).toContain("The VNC server refused the connection: no <b>access</b>");
    expect(alert).not.toContain("\u202e");
    expect(alert).not.toContain("The display connection ended.");
  });

  for (const [event, text] of [
    ["credentialsrequired", "asks for a password"],
    ["serververification", "asks the app to check its key"],
  ]) {
    it(`stops when the VNC server sends ${event}`, async () => {
      renderTab();
      await connected();
      const r = rfb();
      act(() => {
        r.dispatchEvent(new CustomEvent(event, { detail: {} }));
      });
      expect(r.disconnected).toBe(1);
      await waitFor(() => expect((r.channel as DisplayChannel).readyState).toBe(3));
      await act(async () => {});
      expect(screen.getByTestId("display-status").getAttribute("data-state")).toBe("failed");
      expect(screen.getByRole("alert").textContent).toContain(text);
    });
  }

  it("shows the error when the display cannot open", async () => {
    // Four other viewers: the limit of the daemon.
    for (let i = 0; i < 4; i++) {
      mockState().displays[`display-other-${i}`] = { sandbox: "sb-7f3a9c", claimed: true };
    }
    novnc.FakeRFB.all.length = 0;
    renderTab();
    await waitFor(() => expect(screen.getByTestId("error-note").getAttribute("data-code")).toBe("too_many_requests"));
    expect(screen.getByTestId("error-note").textContent).toBe(
      "Cannot connect to the display: sandbox claude-sandpit has 4 open display viewers, the limitClose a viewer of the sandbox, and try again.",
    );
    expect(novnc.FakeRFB.all.length).toBe(0);
    expect(screen.getByTestId("display-connect").textContent).toBe("Connect again");
  });

  it("asks to start a sandbox that does not run", async () => {
    mockState().sandboxes[0].state = "stopped" as api.SandboxState;
    const onStart = vi.fn();
    novnc.FakeRFB.all.length = 0;
    renderTab(sandbox(), onStart);
    expect(screen.getByTestId("display-status").textContent).toBe("The sandbox does not run.");
    expect(screen.getByTestId("display-screen").hidden).toBe(true);
    fireEvent.click(screen.getByTestId("display-stopped").querySelector("button")!);
    expect(onStart).toHaveBeenCalledTimes(1);
    expect(mockCalls("DisplayService.Status").length).toBe(0);
    expect(mockCalls("DisplayService.Open").length).toBe(0);
  });

  it("waits while the display starts", async () => {
    mockState().displayState["sb-7f3a9c"] = { state: "starting" };
    renderTab();
    await waitFor(() => expect(screen.getByTestId("display-status").textContent).toBe("The display starts…"));
    expect(mockCalls("DisplayService.Open").length).toBe(0);
    expect((screen.getByTestId("display-connect") as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a display that failed, with the error of the guest as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderTab(sandbox("sb-2b81d0"));
    await waitFor(() => expect(screen.getByTestId("display-failed")).toBeTruthy());
    expect(screen.getByTestId("display-status").textContent).toBe("The display does not work.");
    expect(screen.getByTestId("display-failed").textContent).toContain("TigerVNC");
    expect(container.querySelector("img, iframe, script, svg, a")).toBeNull();
    expect(screen.getByTestId("display-failed").textContent).not.toBe("");
    expect(mockCalls("DisplayService.Open").length).toBe(0);
  });

  it("shows the desktop name of the guest as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderTab();
    await connected();
    act(() => rfb().name(probeText));
    const name = screen.getByTestId("display-name");
    expect(name.textContent).toContain("Desktop: ");
    expect(container.querySelector("img, iframe, script, svg, a")).toBeNull();
    // Control and direction characters do not reach the page.
    // eslint-disable-next-line no-control-regex
    expect(name.textContent).not.toMatch(/[\u0000-\u0008\u000b-\u001f\u202a-\u202e\u2066-\u2069]/);
    expect(name.textContent).toContain(probes.img.slice(0, 4));
  });

  it("shows a sandbox with no display", async () => {
    const sb = sandbox("sb-2b81d0");
    renderTab(sb);
    await waitFor(() => expect(screen.getByTestId("display-off")).toBeTruthy());
    expect(screen.getByTestId("display-screen").hidden).toBe(true);
    expect(mockCalls("DisplayService.Open").length).toBe(0);
  });
});
