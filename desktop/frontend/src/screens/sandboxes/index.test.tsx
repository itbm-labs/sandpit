// The Sandboxes screen against the mock services.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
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
