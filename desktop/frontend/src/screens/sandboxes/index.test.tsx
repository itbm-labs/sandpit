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
