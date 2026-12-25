// The Terminal tab against the mock attach stream. xterm.js needs a real
// browser, so a fake terminal takes its place here (mock/xterm.ts); the
// Playwright test uses the real one.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { continueNext, continues } from "../../lib/continue.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState } from "../../mock/index.ts";
import { FakeFitAddon, FakeSearchAddon, FakeTerminal } from "../../mock/xterm.ts";
import { MaxShells, TerminalTab } from "./TerminalTab.tsx";

vi.mock("@xterm/xterm", () => ({ Terminal: FakeTerminal }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: FakeFitAddon }));
vi.mock("@xterm/addon-search", () => ({ SearchAddon: FakeSearchAddon }));

function term() {
  const t = FakeTerminal.all.at(-1);
  if (!t) {
    throw new Error("no terminal");
  }
  return t;
}

function sandbox(id: string): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return JSON.parse(JSON.stringify(sb)) as api.Sandbox;
}

const notStarted = () => Promise.resolve(false);

type LinkHandler = { activate: (ev: MouseEvent, text: string) => void; allowNonHttpProtocols?: boolean };

async function connected() {
  await waitFor(() => expect(term().output).toContain("hello from the sandbox"));
  await waitFor(() => expect(screen.getByTestId("terminal-status").dataset.state).toBe("open"));
}

const tabNames = () => within(screen.getByTestId("terminal-sessions")).getAllByRole("tab").map((t) => t.textContent);
const selected = () => within(screen.getByTestId("terminal-sessions")).getByRole("tab", { selected: true }).textContent;

function key(init: KeyboardEventInit): KeyboardEvent {
  return new KeyboardEvent("keydown", { cancelable: true, ...init });
}

/** clipboard returns the texts that the page copies. */
function clipboard(): string[] {
  const copied: string[] = [];
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: () => {
      copied.push((document.activeElement as HTMLTextAreaElement).value);
      return true;
    },
  });
  return copied;
}

beforeEach(() => {
  localStorage.clear();
  FakeTerminal.all = [];
});

describe("Terminal tab", () => {
  it("opens the agent session and shows its output", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(mockCalls("TerminalService.Open").map((c) => c.args)).toEqual([["sb-7f3a9c", "agent", 80, 24]]);
    expect(screen.getByTestId("terminal-status").textContent).toBe("Connected to the agent session.");
  });

  it("goes on with a conversation that the user continued from the history", async () => {
    continueNext("sb-7f3a9c");
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(mockCalls("TerminalService.Continue").map((c) => c.args)).toEqual([["sb-7f3a9c", 80, 24]]);
    expect(mockCalls("TerminalService.Open")).toEqual([]);
    expect(continues("sb-7f3a9c")).toBe(false);
  });

  // The search addon only reads the output of the terminal.
  it("has a scrollback of 5000 lines and no clipboard or web links addon", () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    const t = term();
    expect(t.options.scrollback).toBe(5000);
    expect(t.addons.length).toBe(2);
    expect(t.addons[0]).toBeInstanceOf(FakeFitAddon);
    expect(t.addons[1]).toBeInstanceOf(FakeSearchAddon);
    expect((t.options.linkHandler as LinkHandler).allowNonHttpProtocols).toBe(false);
  });

  it("sends the keys and shows the echo, then the exit code", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    act(() => term().type("echo hi\r"));
    await waitFor(() => expect(term().output).toContain("echo hi"));
    act(() => term().type("exit\r"));
    await waitFor(() => expect(screen.getByTestId("terminal-status").dataset.state).toBe("exited"));
    expect(screen.getByTestId("terminal-status").textContent).toBe("The command ended with exit code 0.");
    expect(screen.getByRole("button", { name: "Connect again" })).toBeTruthy();
  });

  it("opens only https links, and only through the native dialog of the app", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    const link = term().options.linkHandler as LinkHandler;
    act(() => link.activate(new MouseEvent("click"), "http://example.com/"));
    await waitFor(() => expect(screen.getByTestId("error-note").textContent).toContain("only https links"));
    act(() => link.activate(new MouseEvent("click"), "java" + "script:alert(1)"));
    act(() => link.activate(new MouseEvent("click"), "https://user:pw@example.com/"));
    expect(mockCalls("AppService.OpenURL")).toEqual([]);
    act(() => link.activate(new MouseEvent("click"), "https://example.com/docs"));
    await waitFor(() => expect(mockCalls("AppService.OpenURL").map((c) => c.args)).toEqual([["https://example.com/docs"]]));
  });

  it("shows the title as cleaned text", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    act(() => term().setTitle("vim \u202Eevil"));
    await waitFor(() => expect(screen.getByTestId("terminal-title").textContent).toBe("Title: vim \uFFFDevil"));
  });

  it("opens shells beside the agent session", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    expect(mockCalls("TerminalService.Open")[1].args).toEqual(["sb-7f3a9c", "shell", 80, 24]);
    // The agent session stays connected.
    expect(mockCalls("TerminalService.Close")).toEqual([]);
    await connected();
    expect(screen.getByTestId("terminal-status").textContent).toBe("Connected to a shell.");
    expect(selected()).toBe("Shell 1");
    expect(FakeTerminal.all.length).toBe(2);
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1", "Shell 2"]));
    const before = FakeTerminal.all[0].focused;
    fireEvent.click(screen.getByTestId("session-agent"));
    expect(screen.getByTestId("terminal-status").textContent).toBe("Connected to the agent session.");
    expect(FakeTerminal.all[0].focused).toBe(before + 1);
    fireEvent.keyDown(screen.getByTestId("session-agent"), { key: "ArrowRight" });
    expect(selected()).toBe("Shell 1");
    expect(document.activeElement).toBe(screen.getAllByTestId("session-shell")[0]);
    fireEvent.keyDown(document.activeElement!, { key: "End" });
    expect(selected()).toBe("Shell 2");
  });

  it("ends a shell after a question, and an ended one at once", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await connected();
    const id = mockCalls("TerminalService.Open").length;
    fireEvent.click(screen.getByTestId("session-close"));
    expect(mockCalls("TerminalService.End")).toEqual([]);
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "End the shell" }));
    await waitFor(() => expect(mockCalls("TerminalService.End").length).toBe(1));
    expect(tabNames()).toEqual(["Agent session"]);
    expect(selected()).toBe("Agent session");
    expect(Object.values(mockState().execs).map((e) => e.kind)).toEqual(["agent"]);
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(id + 1));
    await connected();
    act(() => term().type("exit\r"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1 (ended)"]));
    expect(screen.getByRole("button", { name: "Start again" })).toBeTruthy();
    fireEvent.keyDown(screen.getByTestId("session-shell"), { key: "Delete" });
    expect(screen.queryByTestId("confirm-dialog")).toBeNull();
    expect(tabNames()).toEqual(["Agent session"]);
  });

  it("connects to the shells again after the user leaves and comes back", async () => {
    const view = render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await connected();
    view.unmount();
    // The agent session closes, and the shell keeps running.
    await waitFor(() => expect(mockCalls("TerminalService.Close").length).toBe(1));
    expect(mockCalls("TerminalService.End")).toEqual([]);
    expect(Object.values(mockState().execs).map((e) => e.kind)).toEqual(["shell"]);
    const opened = mockCalls("TerminalService.Open").length;
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    fireEvent.click(screen.getByTestId("session-shell"));
    await connected();
    expect(mockCalls("TerminalService.Open").length).toBe(opened + 1);
    expect(mockCalls("TerminalService.Open").at(-1)?.args[1]).toBe("agent");
  });

  it("connects a shell to the same session after a disconnect", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await connected();
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    expect(screen.getByTestId("terminal-status").textContent).toContain("keeps running");
    fireEvent.click(screen.getByRole("button", { name: "Connect again" }));
    await connected();
    expect(mockCalls("TerminalService.Open").length).toBe(2);
    expect(mockCalls("TerminalService.Close")).toEqual([]);
  });

  // The end of a connection is not the end of the command.
  it("connects to the same shell after the connection failed", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await connected();
    act(() => term().type("drop\r"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1 (not connected)"]));
    expect(screen.getByTestId("terminal-status").textContent).toContain("The shell can still run");
    // The daemon is away: the app opens no other shell.
    mockState().daemonUp = false;
    fireEvent.click(screen.getByRole("button", { name: "Connect again" }));
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("unavailable"));
    mockState().daemonUp = true;
    fireEvent.click(await screen.findByRole("button", { name: "Connect again" }));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await waitFor(() => expect(screen.getByTestId("terminal-status").dataset.state).toBe("open"));
    expect(mockCalls("TerminalService.Open").map((c) => c.args[1])).toEqual(["agent", "shell"]);
    expect(Object.values(mockState().execs).filter((e) => e.kind === "shell").length).toBe(1);
  });

  it("starts a new shell only after the daemon has no such session", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await connected();
    act(() => term().type("drop\r"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1 (not connected)"]));
    // The user can end a shell that has no connection, after a question.
    fireEvent.click(screen.getByTestId("session-close"));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    for (const [id, e] of Object.entries(mockState().execs)) {
      if (e.kind === "shell") {
        delete mockState().execs[id];
      }
    }
    fireEvent.click(screen.getByRole("button", { name: "Connect again" }));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1 (ended)"]));
    expect(screen.getByTestId("terminal-status").textContent).toBe("The command ended.");
    expect(mockCalls("TerminalService.Open").length).toBe(2);
    fireEvent.click(screen.getByRole("button", { name: "Start again" }));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    expect(mockCalls("TerminalService.Open").length).toBe(3);
  });

  // The app has a limit for its sessions, so it must forget each one that
  // it does not use any more.
  it("forgets a session that ended before it opens the next one", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    act(() => term().type("exit\r"));
    await waitFor(() => expect(screen.getByTestId("terminal-status").dataset.state).toBe("exited"));
    fireEvent.click(screen.getByRole("button", { name: "Connect again" }));
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(2));
    await connected();
    expect(Object.keys(mockState().execs).length).toBe(1);
    fireEvent.click(screen.getByTestId("terminal-new-shell"));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    await connected();
    act(() => term().type("exit\r"));
    fireEvent.click(await screen.findByRole("button", { name: "Start again" }));
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(4));
    await waitFor(() => expect(tabNames()).toEqual(["Agent session", "Shell 1"]));
    expect(Object.keys(mockState().execs).length).toBe(2);
  });

  it("drops the shells when the sandbox stops, and has a limit", async () => {
    const sb = sandbox("sb-7f3a9c");
    for (let i = 1; i <= MaxShells; i++) {
      mockState().execs[`exec-s${i}`] = { sandbox: sb.id, kind: "shell", number: i };
    }
    const view = render(<TerminalTab sandbox={sb} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await waitFor(() => expect(tabNames().length).toBe(MaxShells + 1));
    const more = screen.getByTestId("terminal-new-shell") as HTMLButtonElement;
    expect(more.disabled).toBe(true);
    expect(more.title).toContain(`${MaxShells} shells`);
    view.rerender(<TerminalTab sandbox={{ ...sb, state: "stopped" as api.SandboxState }} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    expect(tabNames()).toEqual(["Agent session"]);
  });

  it("copies the selection with Ctrl+Shift+C, and leaves Ctrl+C to the command", async () => {
    const copied = clipboard();
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    term().selection = "hello";
    expect(term().keys(key({ key: "c", code: "KeyC", ctrlKey: true }))).toBe(true);
    expect(copied).toEqual([]);
    const e = key({ key: "C", code: "KeyC", ctrlKey: true, shiftKey: true });
    expect(term().keys(e)).toBe(false);
    expect(e.defaultPrevented).toBe(true);
    expect(copied).toEqual(["hello"]);
  });

  it("changes the size of the text, and keeps it", async () => {
    const view = render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(term().options.fontSize).toBe(13);
    act(() => void term().keys(key({ key: "+", ctrlKey: true, shiftKey: true })));
    act(() => void term().keys(key({ key: "=", ctrlKey: true })));
    expect(term().options.fontSize).toBe(15);
    fireEvent.click(screen.getByRole("button", { name: "Smaller text" }));
    expect(term().options.fontSize).toBe(14);
    view.unmount();
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(term().options.fontSize).toBe(14);
    act(() => void term().keys(key({ key: "0", ctrlKey: true })));
    expect(term().options.fontSize).toBe(13);
  });

  it("has a menu for a right click", async () => {
    const copied = clipboard();
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    const box = screen.getByTestId("terminal");
    fireEvent.contextMenu(box, { clientX: 50, clientY: 60 });
    const names = () => screen.getAllByRole("menuitem").map((m) => m.textContent);
    expect(names()).toEqual(["Copy", "Paste…", "Select all", "Clear", "Find…"]);
    expect((screen.getByRole("menuitem", { name: "Copy" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("menuitem", { name: "Select all" }));
    expect(screen.queryByRole("menu")).toBeNull();
    fireEvent.contextMenu(box, { clientX: 50, clientY: 60 });
    fireEvent.click(screen.getByRole("menuitem", { name: "Copy" }));
    // A text field has one kind of line end.
    expect(copied).toEqual([term().output.replaceAll("\r\n", "\n")]);
    fireEvent.contextMenu(box, { clientX: 0, clientY: 0 });
    fireEvent.click(screen.getByRole("menuitem", { name: "Clear" }));
    expect(term().cleared).toBe(1);
  });

  it("pastes the text that the Go side gives, with no control characters", async () => {
    mockState().clipboard = "ls\u001b[201~\r\nrm\u0003 -rf\tx";
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    const id = Object.keys(mockState().execs)[0];
    fireEvent.contextMenu(screen.getByTestId("terminal"), { clientX: 50, clientY: 60 });
    fireEvent.click(screen.getByRole("menuitem", { name: "Paste…" }));
    await waitFor(() => expect(term().pasted).toEqual(["ls[201~\r\nrm -rf\tx"]));
    expect(mockCalls("TerminalService.Paste").map((c) => c.args)).toEqual([[id]]);
    // The user selected Cancel in the native dialog.
    mockState().clipboard = "";
    fireEvent.contextMenu(screen.getByTestId("terminal"), { clientX: 50, clientY: 60 });
    fireEvent.click(screen.getByRole("menuitem", { name: "Paste…" }));
    await waitFor(() => expect(mockCalls("TerminalService.Paste").length).toBe(2));
    expect(term().pasted.length).toBe(1);
  });

  it("cleans a paste of the browser", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    const e = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(e, "clipboardData", { value: { getData: () => "a\u001b[201~b" } });
    act(() => void screen.getByTestId("terminal").dispatchEvent(e));
    expect(e.defaultPrevented).toBe(true);
    expect(term().pasted).toEqual(["a[201~b"]);
  });

  it("finds text in the output, from the last line up", async () => {
    FakeSearchAddon.calls = [];
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    act(() => void term().keys(key({ key: "F", code: "KeyF", ctrlKey: true, shiftKey: true })));
    const field = screen.getByRole("textbox", { name: "Find in the terminal" });
    expect(document.activeElement).toBe(field);
    fireEvent.change(field, { target: { value: "hello" } });
    fireEvent.keyDown(field, { key: "Enter" });
    fireEvent.keyDown(field, { key: "Enter", shiftKey: true });
    expect(FakeSearchAddon.calls).toEqual(["previous hello", "previous hello", "next hello"]);
    expect(screen.getByTestId("terminal-find").textContent).toContain("1 of 2");
    const before = term().focused;
    fireEvent.keyDown(field, { key: "Escape" });
    expect(screen.queryByTestId("terminal-find")).toBeNull();
    expect(term().focused).toBe(before + 1);
  });

  it("has a key that leaves the terminal", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(term().keys(key({ key: "Tab" }))).toBe(true);
    act(() => void term().keys(key({ key: "M", code: "KeyM", ctrlKey: true, shiftKey: true })));
    expect(document.activeElement).toBe(screen.getByTestId("session-agent"));
  });

  it("disconnects and connects again", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    await waitFor(() => expect(screen.getByTestId("terminal-status").dataset.state).toBe("closed"));
    expect(mockCalls("TerminalService.Close").length).toBe(1);
    fireEvent.click(screen.getByRole("button", { name: "Connect again" }));
    await connected();
    expect(mockCalls("TerminalService.Open").length).toBe(2);
  });

  it("closes the session and the terminal when the tab goes away", async () => {
    const view = render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    const t = term();
    view.unmount();
    expect(t.disposed).toBe(true);
    await waitFor(() => expect(mockCalls("TerminalService.Close").length).toBe(1));
    expect(Object.keys(mockState().execs)).toEqual([]);
  });

  it("asks to start a stopped sandbox and opens no session", async () => {
    const onStart = vi.fn();
    render(<TerminalTab sandbox={sandbox("sb-c4e512")} busy={false} onStart={onStart} onStartToContinue={notStarted} />);
    expect(screen.getByTestId("terminal-stopped")).toBeTruthy();
    expect(screen.getByTestId("terminal-status").dataset.state).toBe("stopped");
    fireEvent.click(screen.getByRole("button", { name: "Start" }));
    expect(onStart).toHaveBeenCalledTimes(1);
    await new Promise((r) => setTimeout(r, 20));
    expect(mockCalls("TerminalService.Open")).toEqual([]);
  });

  it("continues the last conversation after the agent ended", async () => {
    mockState().conversation = true;
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(screen.queryByTestId("terminal-continue")).toBeNull();
    act(() => term().type("exit\r"));
    fireEvent.click(await screen.findByTestId("terminal-continue"));
    await connected();
    expect(mockCalls("TerminalService.Continue").map((c) => c.args)).toEqual([["sb-7f3a9c", 80, 24]]);
    expect(mockCalls("TerminalService.Open").length).toBe(1);
    expect(screen.queryByTestId("terminal-note")).toBeNull();
    // The usual connect starts a new conversation again.
    act(() => term().type("exit\r"));
    fireEvent.click(await screen.findByRole("button", { name: "Connect again" }));
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(2));
    expect(mockCalls("TerminalService.Continue").length).toBe(1);
  });

  it("starts a stopped sandbox to continue, and says when there is no conversation", async () => {
    const start = vi.fn(() => Promise.resolve(true));
    const view = render(<TerminalTab sandbox={sandbox("sb-c4e512")} busy={false} onStart={() => undefined} onStartToContinue={start} />);
    fireEvent.click(screen.getByTestId("terminal-start-continue"));
    await waitFor(() => expect(start).toHaveBeenCalledTimes(1));
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512");
    if (sb) {
      sb.state = "running" as api.SandboxState;
    }
    view.rerender(<TerminalTab sandbox={sandbox("sb-c4e512")} busy={false} onStart={() => undefined} onStartToContinue={start} />);
    await connected();
    expect(mockCalls("TerminalService.Continue").length).toBe(1);
    expect(mockCalls("TerminalService.Open")).toEqual([]);
    expect(screen.getByTestId("terminal-note").textContent).toContain("no earlier conversation");
  });

  it("offers no conversation of a shell", () => {
    const sb = { ...sandbox("sb-c4e512"), agent: "shell" };
    render(<TerminalTab sandbox={sb} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    expect(screen.queryByTestId("terminal-start-continue")).toBeNull();
  });

  it("shows the error of the daemon when no session opens", async () => {
    mockState().daemonUp = false;
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("unavailable"));
    expect(screen.getByTestId("terminal-status").dataset.state).toBe("failed");
  });

  it("shows the output of the xss scenario as terminal text only", async () => {
    const { resetMock } = await import("../../mock/index.ts");
    resetMock("xss", { opDelay: 0 });
    const { container } = render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(term().output).toContain("img src=x");
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
  });
});
