// The keyboard shortcuts and the command palette in the shell of the app.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { App } from "../App.tsx";
import { startDaemonWatch } from "../lib/daemon.ts";
import { navigate } from "../lib/router.ts";
import { mockCalls, mockState, resetMock } from "../mock/index.ts";
import { probes } from "../mock/probes.ts";
import "../screens/settings/index.tsx";
import { allSections } from "../screens/settings/sections.ts";
import { type Command, commands, findCommands, SettingsParts } from "./commands.ts";

const press = (key: string, init: KeyboardEventInit = {}, target: Element = document.body) => fireEvent.keyDown(target, { key, ...init });
const ctrl = (key: string, target?: Element) => press(key, { ctrlKey: true }, target);
const field = () => screen.getByRole("combobox", { name: "Find a sandbox, a screen or an action" });
const items = () => screen.queryAllByTestId("palette-item").map((e) => e.querySelector(".palette-label")?.textContent);
const option = () => within(screen.getByTestId("palette")).getByRole("option", { selected: true });
const selected = () => option().querySelector(".palette-label")?.textContent;

async function shell(path = "/sandboxes") {
  window.location.hash = `#${path}`;
  startDaemonWatch();
  render(<App />);
  await screen.findByText("Daemon connected");
}

async function palette() {
  ctrl("k");
  await waitFor(() => expect(items()).toContain("Open claude-sandpit"));
}

describe("the shortcuts of the shell", () => {
  it("go to the screens and to the settings", async () => {
    await shell();
    const seen: string[] = [];
    for (const n of ["1", "2", "3", "4", "5", "6", "7", "8", "9"]) {
      ctrl(n);
      seen.push(window.location.hash);
    }
    expect(seen).toEqual(["#/sandboxes", "#/tasks", "#/history", "#/usage", "#/policy", "#/approvals", "#/secrets", "#/mcp", "#/templates"]);
    ctrl("1");
    ctrl(",");
    expect(window.location.hash).toBe("#/settings");
  });

  it("open the dialog of a new sandbox from another screen", async () => {
    await shell("/policy");
    ctrl("n");
    expect(await screen.findByTestId("new-sandbox")).toBeTruthy();
    expect(window.location.hash).toBe("#/sandboxes");
    // A second press does not open another one, and the dialog keeps the keys.
    ctrl("n");
    ctrl("2");
    expect(screen.getAllByRole("dialog").length).toBe(1);
    expect(window.location.hash).toBe("#/sandboxes");
    press("Escape");
    expect(screen.queryByRole("dialog")).toBeNull();
    // The Sandboxes screen shows now, so the dialog opens at once.
    ctrl("n");
    expect(screen.getByTestId("new-sandbox")).toBeTruthy();
  });

  it("go to the page with the start button while the daemon does not run", async () => {
    resetMock("down", { opDelay: 0 });
    window.location.hash = "#/settings";
    startDaemonWatch();
    render(<App />);
    await screen.findByText("Daemon not reachable");
    ctrl("n");
    expect(await screen.findByTestId("no-daemon")).toBeTruthy();
    expect(screen.queryByTestId("new-sandbox")).toBeNull();
  });

  it("go to the filter with /, and show the list with ?", async () => {
    await shell();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(4));
    expect(press("/")).toBe(false);
    expect(document.activeElement).toBe(screen.getByTestId("sandbox-filter"));
    // In the filter, the keys type text.
    expect(press("/", {}, screen.getByTestId("sandbox-filter"))).toBe(true);
    expect(press("?", {}, screen.getByTestId("sandbox-filter"))).toBe(true);
    expect(screen.queryByRole("dialog")).toBeNull();
    press("?");
    const help = screen.getByTestId("shortcuts");
    expect(help.textContent).toContain("Ctrl+KFind a sandbox");
    expect(within(help).getByRole("heading", { name: "In a terminal" })).toBeTruthy();
    expect(help.textContent).toContain("Ctrl+Shift+MMove the focus out of the terminal");
    expect(help.textContent).toContain("Ctrl+Shift+CCopy the selected text");
    expect(help.textContent).toContain("In a terminal, you can also press Ctrl+Shift+M first.");
    press("Escape");
    expect(screen.queryByTestId("shortcuts")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Keyboard shortcuts" }));
    expect(screen.getByTestId("shortcuts")).toBeTruthy();
  });

  it("have no effect in the approval window", async () => {
    window.location.hash = "#/approval";
    startDaemonWatch();
    render(<App />);
    await screen.findByTestId("screen-approval");
    ctrl("k");
    ctrl("2");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(window.location.hash).toBe("#/approval");
  });
});

describe("the command palette", () => {
  it("opens a sandbox with the keys, and closes with the same shortcut", async () => {
    await shell("/policy");
    await palette();
    expect(document.activeElement).toBe(field());
    expect(items().slice(0, 5)).toEqual(["Open claude-sandpit", "Open codex-webapp", "Open gemini-docs", "Open shell-scratch", "New sandbox"]);
    ctrl("k", field());
    expect(screen.queryByTestId("palette")).toBeNull();
    fireEvent.click(screen.getByTestId("nav-find"));
    await waitFor(() => expect(items().length).toBeGreaterThan(4));
    expect(selected()).toBe("Open claude-sandpit");
    press("ArrowDown", {}, field());
    expect(selected()).toBe("Open codex-webapp");
    expect(field().getAttribute("aria-activedescendant")).toBe(option().id);
    press("ArrowUp", {}, field());
    press("ArrowUp", {}, field());
    expect(selected()).toBe("Keyboard shortcuts");
    press("ArrowDown", {}, field());
    press("Enter", {}, field());
    expect(window.location.hash).toBe("#/sandboxes/sb-7f3a9c");
    expect(screen.queryByTestId("palette")).toBeNull();
  });

  it("finds an action of a sandbox and runs it", async () => {
    await shell();
    await palette();
    fireEvent.change(field(), { target: { value: "stop claude" } });
    expect(items()).toEqual(["Stop claude-sandpit"]);
    press("Enter", {}, field());
    await waitFor(() => expect(screen.getByTestId("toast").textContent).toContain("The sandbox claude-sandpit stopped."));
    expect(mockCalls("SandboxService.Stop").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
  });

  it("shows the error of an action", async () => {
    await shell();
    await palette();
    mockState().sandboxes = [];
    fireEvent.change(field(), { target: { value: "start gemini" } });
    fireEvent.click(screen.getByTestId("palette-item"));
    await waitFor(() => expect(screen.getByTestId("toast").textContent).toContain("Cannot start the sandbox gemini-docs"));
  });

  it("tells that nothing was found", async () => {
    await shell();
    await palette();
    fireEvent.change(field(), { target: { value: "zzz" } });
    expect(items()).toEqual([]);
    expect(within(screen.getByTestId("palette")).getByRole("status").textContent).toContain("Nothing found");
    expect(field().getAttribute("aria-activedescendant")).toBeNull();
    press("Enter", {}, field());
    press("ArrowDown", {}, field());
    expect(screen.getByTestId("palette")).toBeTruthy();
  });

  it("goes from the palette to the list of the shortcuts and to a new sandbox", async () => {
    await shell("/secrets");
    await palette();
    fireEvent.change(field(), { target: { value: "keyboard" } });
    press("Enter", {}, field());
    expect(screen.getByTestId("shortcuts")).toBeTruthy();
    press("Escape");
    await palette();
    fireEvent.change(field(), { target: { value: "new sandbox" } });
    press("Enter", {}, field());
    expect(await screen.findByTestId("new-sandbox")).toBeTruthy();
  });

  it("shows hostile names as text", async () => {
    resetMock("xss", { opDelay: 0 });
    await shell("/policy");
    ctrl("k");
    await waitFor(() => expect(items().some((t) => t?.includes(probes.img))).toBe(true));
    const box = screen.getByTestId("palette");
    expect(box.querySelector("img, iframe, script, svg")).toBeNull();
    expect(box.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069\u200B]/);
  });

  it("knows each part of the settings", () => {
    expect(SettingsParts).toEqual(allSections().map(({ id, title }) => ({ id, title })));
  });

  it("puts the best result first", () => {
    const sb = (name: string, agent = "claude") =>
      ({ sandbox: { id: name, name, agent, state: "stopped", mode: "direct", workspace: `/src/${name}` } }) as never;
    const all = commands({ rows: [sb("claude-api"), sb("my-policy"), sb("web", "codex")], connected: true, onHelp: () => undefined });
    const find = (q: string) => findCommands(all, q).map((c: Command) => [c.label, c.name].filter(Boolean).join(" "));
    expect(find("network policy")[0]).toBe("Network policy");
    expect(find("claude")[0]).toBe("Open claude-api");
    expect(find("web")[0]).toBe("Open web");
    expect(find("start web")).toEqual(["Start web"]);
    expect(find("codex")).toEqual(["Open web", "Start web", "Show the overview of web", "Show the network requests of web", "Show the checkpoints of web", "Show the settings of web"]);
    expect(find("mcp")).toEqual(["MCP servers"]);
    expect(find("")).not.toContain("Start web");
  });

  it("closes when the screen changes in another way", async () => {
    await shell();
    await palette();
    act(() => navigate("/approval"));
    await screen.findByTestId("screen-approval");
    expect(screen.queryByTestId("palette")).toBeNull();
  });
});
