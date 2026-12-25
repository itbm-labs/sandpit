// The Sandboxes screen against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { checkDaemon, startDaemonWatch } from "../../lib/daemon.ts";
import { startEvents } from "../../lib/events.ts";
import { sendEvents, mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SandboxesScreen from "./index.tsx";

function renderScreen() {
  return render(<SandboxesScreen params={{}} path="/sandboxes" />);
}

async function rows(): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBeGreaterThan(0));
  return screen.getAllByTestId("sandbox-row");
}

function row(id: string): HTMLElement {
  const el = screen.getAllByTestId("sandbox-row").find((r) => r.dataset.id === id);
  if (!el) {
    throw new Error(`no row ${id}`);
  }
  return el;
}

const names = () => screen.queryAllByTestId("sandbox-name").map((e) => e.textContent);
const box = (name: string) => screen.getByRole("checkbox", { name: `Select ${name}` }) as HTMLInputElement;
const all = () => screen.getByRole("checkbox", { name: "Select all sandboxes in the list" }) as HTMLInputElement;

// openNewSandbox opens the dialog. The button works only while the app has a
// connection to the daemon.
async function openNewSandbox(): Promise<HTMLElement> {
  startDaemonWatch();
  const button = screen.getByRole<HTMLButtonElement>("button", { name: "New sandbox" });
  await waitFor(() => expect(button.disabled).toBe(false));
  fireEvent.click(button);
  return screen.getByTestId("new-sandbox");
}

describe("Sandboxes screen", () => {
  it("lists the sandboxes by name", async () => {
    renderScreen();
    const list = await rows();
    expect(list.map((r) => within(r).getByTestId("sandbox-name").textContent)).toEqual([
      "claude-sandpit",
      "codex-webapp",
      "gemini-docs",
      "shell-scratch",
    ]);
    expect(screen.getByText("4 sandboxes, 2 running")).toBeTruthy();
    expect(within(row("sb-7f3a9c")).getByTestId("sandbox-cpu").textContent).toBe("23 %");
    expect(within(row("sb-c4e512")).getByTestId("sandbox-cpu").textContent).toBe("-");
  });

  it("tells what an agent does, and lists again when that changes", async () => {
    startEvents();
    renderScreen();
    await rows();
    expect(within(row("sb-7f3a9c")).getByTestId("agent-badge").textContent).toBe("Waits for permission");
    expect(within(row("sb-2b81d0")).queryByTestId("agent-badge")).toBeNull();
    const sb = mockState().sandboxes.find((s) => s.id === "sb-7f3a9c")!;
    sb.agent_status = { ...sb.agent_status!, state: "finished" as NonNullable<typeof sb.agent_status>["state"] };
    act(() => sendEvents([{ type: "agent.state", sandbox: "claude-sandpit", data: { state: "finished" } }]));
    await waitFor(() => expect(within(row("sb-7f3a9c")).getByTestId("agent-badge").textContent).toBe("Finished"));
  });

  it("shows the empty state", async () => {
    resetMock("empty", { opDelay: 0 });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("sandboxes-empty")).toBeTruthy());
  });

  it("stops a running sandbox", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "Stop claude-sandpit" }));
    await waitFor(() => expect(within(row("sb-7f3a9c")).getByRole("button", { name: "Start claude-sandpit" })).toBeTruthy());
    expect(mockCalls("SandboxService.Stop").map((c) => c.args)).toEqual([["sb-7f3a9c"]]);
    expect(mockCalls("SandboxService.Wait").length).toBe(1);
  });

  it("removes a running sandbox with force after the user agrees", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "More actions for claude-sandpit" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("claude-sandpit");
    expect(dialog.textContent).toContain("Sandpit stops it first");
    expect(mockCalls("SandboxService.Remove")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(3));
    expect(mockCalls("SandboxService.Remove").map((c) => c.args)).toEqual([["sb-7f3a9c", true]]);
  });

  it("tells that a remove loses conversations", async () => {
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512");
    sb!.history_gap = "The history can miss the last conversations of the agent.";
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-c4e512")).getByRole("button", { name: "More actions for gemini-docs" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    expect(screen.getByTestId("confirm-dialog").textContent).toContain(
      "The history can miss the last conversations of the agent. To copy the conversations first,",
    );
  });

  it("tells which work of a clone goes away with the sandbox", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-c4e512")).getByRole("button", { name: "More actions for gemini-docs" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    expect(screen.getAllByTestId("remove-clone").map((p) => p.textContent)).toEqual([
      "The clone has 1 file that is not committed. This work is lost.",
    ]);
    expect(screen.queryByTestId("remove-worktree")).toBeNull();
  });

  it("removes the Git worktree only when the user selects it", async () => {
    const sb = mockState().sandboxes.find((s) => s.id === "sb-7f3a9c");
    if (!sb) {
      throw new Error("no sandbox");
    }
    sb.worktree = { branch: "feat/x", new_branch: true, repository: "/home/dev/src/app" };
    renderScreen();
    await rows();
    const open = () => {
      fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "More actions for claude-sandpit" }));
      fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
      return screen.getByTestId("confirm-dialog");
    };
    let dialog = open();
    expect(dialog.textContent).toContain("The worktree and its branch stay on the host.");
    fireEvent.click(within(dialog).getByTestId("remove-worktree"));
    expect(dialog.textContent).toContain("Sandpit refuses this when the worktree has work that is lost");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    // A new question starts with the box off.
    dialog = open();
    expect((within(dialog).getByTestId("remove-worktree") as HTMLInputElement).checked).toBe(false);
    fireEvent.click(within(dialog).getByTestId("remove-worktree"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(3));
    expect(mockCalls("SandboxService.RemoveWithWorktree").map((c) => c.args)).toEqual([["sb-7f3a9c", true]]);
    expect(mockCalls("SandboxService.Remove")).toEqual([]);
  });

  it("names the sandboxes with work in a clone first in a long question", async () => {
    const docs = mockState().sandboxes.find((s) => s.id === "sb-c4e512")!;
    docs.name = "zz-docs";
    for (let i = 0; i < 10; i++) {
      mockState().sandboxes.push({ ...docs, id: `sb-0000${i}`, name: `a${i}`, mode: "mountless" as typeof docs.mode, clone: undefined });
    }
    renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("sandbox-row").length).toBe(14));
    fireEvent.click(all());
    fireEvent.click(screen.getByTestId("bulk-remove"));
    const items = Array.from(screen.getByTestId("remove-names").querySelectorAll("li")).map((e) => e.textContent);
    expect(items[0]).toBe("zz-docsThe clone has 1 file that is not committed. This work is lost.");
    expect(items.at(-1)).toBe("and 4 more");
  });

  it("does not remove when the user cancels", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-c4e512")).getByRole("button", { name: "More actions for gemini-docs" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByTestId("confirm-dialog")).toBeNull();
    expect(mockCalls("SandboxService.Remove")).toEqual([]);
  });

  it("shows the error of a failed action", async () => {
    renderScreen();
    await rows();
    mockState().sandboxes = mockState().sandboxes.filter((s) => s.id !== "sb-7f3a9c");
    fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "Stop claude-sandpit" }));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot stop the sandbox");
    expect(note.dataset.code).toBe("not_found");
    fireEvent.click(within(note).getByRole("button", { name: "Close the error message" }));
    expect(screen.queryByTestId("error-note")).toBeNull();
  });

  it("has no action while the daemon is not reachable, and forgets the error of an action after it answers", async () => {
    startDaemonWatch();
    renderScreen();
    await rows();
    fireEvent.click(box("claude-sandpit"));
    const button = (name: string) => screen.getByRole("button", { name }) as HTMLButtonElement;
    await waitFor(() => expect(button("Refresh").disabled).toBe(false));
    // The app does not know yet that the daemon ended.
    mockState().daemonUp = false;
    fireEvent.click(button("Stop claude-sandpit"));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot stop the sandbox");
    expect(note.dataset.code).toBe("unavailable");
    // The failed action makes the app look for the daemon at once.
    await waitFor(() => expect(button("Stop claude-sandpit").disabled).toBe(true));
    for (const name of ["Open a terminal in claude-sandpit", "Start gemini-docs", "Stop 1", "Remove 1…"]) {
      expect(button(name).disabled, name).toBe(true);
      expect(button(name).title, name).toBe("The Sandpit daemon is not reachable");
    }
    fireEvent.click(button("More actions for claude-sandpit"));
    for (const item of screen.getAllByRole("menuitem")) {
      expect(item.getAttribute("aria-disabled") ?? String((item as HTMLButtonElement).disabled), item.textContent).toBe("true");
      expect(item.title).toBe("The Sandpit daemon is not reachable");
    }
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    mockState().daemonUp = true;
    await act(() => checkDaemon());
    expect(screen.queryByTestId("error-note")).toBeNull();
    expect(button("Stop claude-sandpit").disabled).toBe(false);
    expect(button("Remove 1…").disabled).toBe(false);
  });

  it("keeps another error after the daemon answers again", async () => {
    startDaemonWatch();
    renderScreen();
    await rows();
    mockState().sandboxes = mockState().sandboxes.filter((s) => s.id !== "sb-7f3a9c");
    fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "Stop claude-sandpit" }));
    expect((await screen.findByTestId("error-note")).dataset.code).toBe("not_found");
    mockState().daemonUp = false;
    await act(() => checkDaemon());
    mockState().daemonUp = true;
    await act(() => checkDaemon());
    expect(screen.getByTestId("error-note").dataset.code).toBe("not_found");
  });

  it("lists again after a state event", async () => {
    startEvents();
    renderScreen();
    await rows();
    const before = mockCalls("SandboxService.List").length;
    const sb = mockState().sandboxes.find((s) => s.id === "sb-c4e512")!;
    sb.state = "running" as typeof sb.state;
    act(() => sendEvents([{ type: "sandbox.state", sandbox: "sb-c4e512", data: { state: "running" } }]));
    await waitFor(() => expect(within(row("sb-c4e512")).getByRole("button", { name: "Stop gemini-docs" })).toBeTruthy());
    expect(mockCalls("SandboxService.List").length).toBeGreaterThan(before);
  });

  it("opens the terminal route", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-7f3a9c")).getByRole("button", { name: "Open a terminal in claude-sandpit" }));
    expect(window.location.hash).toBe("#/sandboxes/sb-7f3a9c/terminal");
  });

  it("opens a sandbox with no host folder in an editor over SSH", async () => {
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-09aa41")).getByRole("button", { name: "More actions for shell-scratch" }));
    const item = screen.getByRole("menuitem", { name: "Open in an editor" }) as HTMLButtonElement;
    await waitFor(() => expect(item.disabled).toBe(false));
    fireEvent.click(item);
    const note = await screen.findByTestId("editor-note");
    expect(note.textContent).toContain("VS Code opens the sandbox shell-scratch over SSH, with the host name shell-scratch.sandpit.");
    expect(within(note).getAllByTestId("editor-note-line")[0].textContent).toContain("sandpit policy allow network update.code.visualstudio.com --sandbox shell-scratch");
    expect(mockCalls("SandboxService.OpenEditor").map((c) => c.args)).toEqual([["sb-09aa41"]]);
    expect(mockCalls("SandboxService.OpenInEditor")).toEqual([]);
    expect(mockCalls("PrefsService.Get").length).toBeGreaterThan(0);
    fireEvent.click(within(note).getByRole("button", { name: "Close the editor message" }));
    expect(screen.queryByTestId("editor-note")).toBeNull();
  });

  it("opens the host folder in an editor when SSH is off", async () => {
    mockState().prefs.editor_remote = false;
    renderScreen();
    await rows();
    await waitFor(() => expect(mockCalls("PrefsService.Get").length).toBe(1));
    fireEvent.click(within(row("sb-09aa41")).getByRole("button", { name: "More actions for shell-scratch" }));
    const item = screen.getByRole("menuitem", { name: "Open in an editor" }) as HTMLButtonElement;
    expect(item.disabled).toBe(true);
    expect(item.title).toContain("Settings > App");
    fireEvent.keyDown(item, { key: "Escape" });
    fireEvent.click(within(row("sb-c4e512")).getByRole("button", { name: "More actions for gemini-docs" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Open in an editor" }));
    await waitFor(() => expect(mockCalls("SandboxService.OpenEditor").map((c) => c.args)).toEqual([["sb-c4e512"]]));
    expect(screen.queryByTestId("editor-note")).toBeNull();
    expect(screen.queryByTestId("error-note")).toBeNull();
  });

  it("shows the error of the editor", async () => {
    mockState().prefs.editor = "zed";
    renderScreen();
    await rows();
    fireEvent.click(within(row("sb-09aa41")).getByRole("button", { name: "More actions for shell-scratch" }));
    const item = screen.getByRole("menuitem", { name: "Open in an editor" }) as HTMLButtonElement;
    await waitFor(() => expect(item.disabled).toBe(false));
    fireEvent.click(item);
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot open the editor");
    expect(note.dataset.code).toBe("invalid_argument");
    expect(screen.queryByTestId("editor-note")).toBeNull();
  });

  it("lists the agents of the user in New sandbox", async () => {
    renderScreen();
    await rows();
    const dialog = await openNewSandbox();
    const own = await within(dialog).findByRole("group", { name: "Your agents" });
    expect(within(own).getAllByRole("radio").map((r) => (r as HTMLInputElement).value)).toEqual(["acme"]);
    expect(within(dialog).queryByTestId("agent-help")).toBeNull();
    fireEvent.click(within(own).getByRole("radio"));
    expect(within(dialog).getByTestId("agent-help").textContent).toBe("The agent of the Acme team");
    expect(dialog.textContent).not.toContain("The shell needs no sign-in");
    fireEvent.change(within(dialog).getByLabelText("Workspace folder"), { target: { value: "/home/dev/src/web" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(mockCalls("JobService.CreateSandbox").length).toBe(1));
    expect(mockCalls("JobService.CreateSandbox")[0].args[0]).toEqual({ agent: "acme", mode: "direct", start: true, workspace: "/home/dev/src/web" });
  });

  it("does not create a sandbox of an agent file that is not valid", async () => {
    resetMock("xss", { opDelay: 0 });
    renderScreen();
    await rows();
    const dialog = await openNewSandbox();
    const broken = await within(dialog).findByTestId("agent-broken");
    expect(broken.textContent).toContain("broken (the agent file is not valid)");
    fireEvent.change(within(dialog).getByLabelText("Workspace folder"), { target: { value: "/home/dev/src/web" } });
    fireEvent.click(within(broken).getByRole("radio"));
    expect(within(dialog).getByTestId("agent-problem").textContent).toContain(`The agent file of broken is not valid: ${probes.img}`);
    expect(within(dialog).getByRole<HTMLButtonElement>("button", { name: "Create" }).disabled).toBe(true);
    fireEvent.submit(dialog.querySelector("form")!);
    expect(mockCalls("JobService.CreateSandbox").length).toBe(0);
    fireEvent.click(within(within(dialog).getByTestId("agent-acme")).getByRole("radio"));
    expect(within(dialog).getByRole<HTMLButtonElement>("button", { name: "Create" }).disabled).toBe(false);
    expect(dialog.querySelector("img, iframe, script, svg")).toBeNull();
    expect(dialog.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069\u200B]/);
  });

  it("shows hostile names as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    await rows();
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect(container.textContent).toContain(probes.img);
    expect(container.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069\u200B]/);
    for (const a of container.querySelectorAll("a")) {
      expect(a.getAttribute("href")).toMatch(/^#\//);
    }
  });
});

describe("the list of the Sandboxes screen", () => {
  it("filters by text and by state, and tells when nothing matches", async () => {
    const { unmount } = renderScreen();
    await rows();
    const filter = screen.getByRole("searchbox", { name: "Filter the sandboxes" }) as HTMLInputElement;
    fireEvent.change(filter, { target: { value: "codex" } });
    expect(names()).toEqual(["codex-webapp"]);
    // The view stays when the user comes back to the screen.
    unmount();
    renderScreen();
    await rows();
    expect(names()).toEqual(["codex-webapp"]);
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "nothing" } });
    expect(names()).toEqual([]);
    expect(screen.getByTestId("sandboxes-empty").textContent).toContain("No sandbox matches the filter.");
    fireEvent.click(screen.getByRole("button", { name: "Clear the filter" }));
    expect(names().length).toBe(4);
    const state = screen.getByRole("combobox", { name: "Show the sandboxes with this state" });
    expect(Array.from(state.querySelectorAll("option")).map((o) => o.textContent)).toEqual([
      "All states (4)",
      "Agent waits for you (1)",
      "Running (2)",
      "Stopped (1)",
      "Error (1)",
    ]);
    fireEvent.change(state, { target: { value: "running" } });
    expect(names()).toEqual(["claude-sandpit", "codex-webapp"]);
  });

  it("clears the filter with Escape", async () => {
    renderScreen();
    await rows();
    const filter = screen.getByRole("searchbox") as HTMLInputElement;
    fireEvent.change(filter, { target: { value: "codex" } });
    fireEvent.keyDown(filter, { key: "Escape" });
    expect(filter.value).toBe("");
    expect(names().length).toBe(4);
  });

  it("sorts with the headers", async () => {
    renderScreen();
    await rows();
    const header = (name: string) => screen.getByRole("columnheader", { name: new RegExp(name) });
    expect(header("Name").getAttribute("aria-sort")).toBe("ascending");
    fireEvent.click(screen.getByRole("button", { name: "Name" }));
    expect(header("Name").getAttribute("aria-sort")).toBe("descending");
    expect(names()).toEqual(["shell-scratch", "gemini-docs", "codex-webapp", "claude-sandpit"]);
    fireEvent.click(screen.getByRole("button", { name: "Memory" }));
    expect(header("Name").getAttribute("aria-sort")).toBeNull();
    expect(header("Memory").getAttribute("aria-sort")).toBe("descending");
    expect(names().slice(0, 2)).toEqual(["codex-webapp", "claude-sandpit"]);
  });

  it("stops and starts the selected sandboxes that can stop or start", async () => {
    renderScreen();
    await rows();
    expect(screen.queryByTestId("bulk-bar")).toBeNull();
    fireEvent.click(all());
    const bar = screen.getByTestId("bulk-bar");
    expect(bar.textContent).toContain("4 selected");
    expect(screen.getByTestId("bulk-start").textContent).toBe("Start 2");
    fireEvent.click(screen.getByTestId("bulk-stop"));
    await waitFor(() => expect(screen.getByTestId("bulk-start").textContent).toBe("Start 4"));
    expect(mockCalls("SandboxService.Stop").map((c) => c.args)).toEqual([["sb-7f3a9c"], ["sb-2b81d0"]]);
    expect((screen.getByTestId("bulk-stop") as HTMLButtonElement).disabled).toBe(true);
    expect(mockCalls("SandboxService.Start")).toEqual([]);
    fireEvent.click(within(bar).getByRole("button", { name: "Clear the selection" }));
    expect(screen.queryByTestId("bulk-bar")).toBeNull();
  });

  it("selects a range with the Shift key", async () => {
    renderScreen();
    await rows();
    fireEvent.click(box("codex-webapp"));
    expect(all().indeterminate).toBe(true);
    fireEvent.click(box("shell-scratch"), { shiftKey: true });
    expect(["claude-sandpit", "codex-webapp", "gemini-docs", "shell-scratch"].map((n) => box(n).checked)).toEqual([false, true, true, true]);
    fireEvent.click(box("claude-sandpit"));
    expect(all().checked).toBe(true);
    expect(all().indeterminate).toBe(false);
  });

  it("removes only the selected sandboxes that show, after a question with their names", async () => {
    renderScreen();
    await rows();
    fireEvent.click(all());
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "co" } });
    fireEvent.click(box("codex-webapp"));
    fireEvent.click(box("codex-webapp"));
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "webapp" } });
    expect(screen.getByTestId("bulk-remove").textContent).toBe("Remove 1…");
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "" } });
    fireEvent.click(box("claude-sandpit"));
    fireEvent.click(screen.getByTestId("bulk-remove"));
    const dialog = screen.getByRole("dialog", { name: "Remove 3 sandboxes?" });
    expect(Array.from(dialog.querySelectorAll("li")).map((e) => e.textContent)).toEqual([
      "codex-webapp (runs now) (review mode)",
      "gemini-docsThe clone has 1 file that is not committed. This work is lost.",
      "shell-scratch",
    ]);
    expect(dialog.textContent).toContain("One of them runs now. Sandpit stops it first.");
    expect(dialog.textContent).toContain("The changes that you did not apply in review mode go away");
    expect(mockCalls("SandboxService.Remove")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove 3 sandboxes" }));
    await waitFor(() => expect(names()).toEqual(["claude-sandpit"]));
    expect(mockCalls("SandboxService.Remove").map((c) => c.args)).toEqual([
      ["sb-2b81d0", true],
      ["sb-c4e512", false],
      ["sb-09aa41", false],
    ]);
    expect(screen.queryByTestId("bulk-bar")).toBeNull();
  });

  it("names each sandbox of an action that failed, and works on the others", async () => {
    renderScreen();
    await rows();
    fireEvent.click(all());
    // Another client removes one of the sandboxes before the list knows it.
    mockState().sandboxes = mockState().sandboxes.filter((s) => s.id !== "sb-7f3a9c");
    fireEvent.click(screen.getByTestId("bulk-stop"));
    const note = await screen.findByTestId("error-note");
    expect(note.textContent).toContain("Cannot stop 1 of 2 sandboxes");
    expect(note.textContent).toContain("claude-sandpit: ");
    expect(mockCalls("SandboxService.Stop").length).toBe(2);
    await waitFor(() => expect(within(row("sb-2b81d0")).getByRole("button", { name: "Start codex-webapp" })).toBeTruthy());
  });
});
