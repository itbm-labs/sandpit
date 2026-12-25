// The Terminal tab against the mock attach stream. xterm.js needs a real
// browser, so a fake terminal takes its place here; the Playwright test
// uses the real one.

import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState } from "../../mock/index.ts";
import { TerminalTab } from "./TerminalTab.tsx";

const xterm = vi.hoisted(() => {
  type Listener<T> = (v: T) => void;
  class FakeTerminal {
    static all: FakeTerminal[] = [];
    options: Record<string, unknown>;
    cols = 80;
    rows = 24;
    output = "";
    addons: unknown[] = [];
    opened = false;
    disposed = false;
    private data: Listener<string>[] = [];
    private title: Listener<string>[] = [];
    constructor(options: Record<string, unknown>) {
      this.options = options;
      FakeTerminal.all.push(this);
    }
    loadAddon(a: unknown) {
      this.addons.push(a);
    }
    open() {
      this.opened = true;
    }
    write(d: string | Uint8Array) {
      this.output += typeof d === "string" ? d : new TextDecoder().decode(d);
    }
    reset() {
      this.output = "";
    }
    focus() {}
    dispose() {
      this.disposed = true;
    }
    onData(cb: Listener<string>) {
      this.data.push(cb);
      return { dispose: () => undefined };
    }
    onBinary() {
      return { dispose: () => undefined };
    }
    onResize() {
      return { dispose: () => undefined };
    }
    onTitleChange(cb: Listener<string>) {
      this.title.push(cb);
      return { dispose: () => undefined };
    }
    type(d: string) {
      for (const cb of this.data) {
        cb(d);
      }
    }
    setTitle(t: string) {
      for (const cb of this.title) {
        cb(t);
      }
    }
  }
  class FakeFitAddon {
    fit() {}
  }
  return { FakeTerminal, FakeFitAddon };
});

vi.mock("@xterm/xterm", () => ({ Terminal: xterm.FakeTerminal }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: xterm.FakeFitAddon }));

function term() {
  const t = xterm.FakeTerminal.all.at(-1);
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

describe("Terminal tab", () => {
  it("opens the agent session and shows its output", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    expect(mockCalls("TerminalService.Open").map((c) => c.args)).toEqual([["sb-7f3a9c", "agent", 80, 24]]);
    expect(screen.getByTestId("terminal-status").textContent).toBe("Connected to the agent session.");
  });

  it("has a scrollback of 5000 lines and no clipboard or web links addon", () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    const t = term();
    expect(t.options.scrollback).toBe(5000);
    expect(t.addons.length).toBe(1);
    expect(t.addons[0]).toBeInstanceOf(xterm.FakeFitAddon);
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

  it("opens a shell when the user selects it, and closes the old session", async () => {
    render(<TerminalTab sandbox={sandbox("sb-7f3a9c")} busy={false} onStart={() => undefined} onStartToContinue={notStarted} />);
    await connected();
    fireEvent.change(screen.getByTestId("terminal-kind"), { target: { value: "shell" } });
    await waitFor(() => expect(mockCalls("TerminalService.Open").length).toBe(2));
    expect(mockCalls("TerminalService.Open")[1].args).toEqual(["sb-7f3a9c", "shell", 80, 24]);
    expect(mockCalls("TerminalService.Close").length).toBe(1);
    await connected();
    expect(screen.getByTestId("terminal-status").textContent).toBe("Connected to a shell.");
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
