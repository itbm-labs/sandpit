// The package caches in the disk use of the "Daemon" part, against the mock
// services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, resetMock, servicesPkg } from "../../mock/index.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import SettingsScreen from "./index.tsx";

const rows = () => screen.getAllByTestId("cache-row");
const box = (row: HTMLElement) => within(row).getByRole("checkbox") as HTMLInputElement;

async function open() {
  const view = render(<SettingsScreen params={{ section: "daemon" }} path="/settings/daemon" />);
  fireEvent.click(within(await screen.findByTestId("disk-caches")).getByRole("button", { name: "Clean up…" }));
  await waitFor(() => expect(rows().length).toBeGreaterThan(0));
  return view;
}

describe("Package caches", () => {
  it("selects the caches that no sandbox has, and removes them", async () => {
    await open();
    expect(rows().map((r) => [box(r).checked, box(r).disabled])).toEqual([
      [false, true],
      [false, false],
      [true, false],
      [true, false],
    ]);
    expect(rows()[1].textContent).toContain("Sandboxes: codex-webapp");
    fireEvent.click(screen.getByTestId("caches-remove"));
    expect((await screen.findByTestId("caches-done")).textContent).toContain("Sandpit removed 2 caches (1.39 GiB).");
    expect(mockCalls("SystemService.RemovePackageCache").map((c) => c.args)).toEqual([["cargo-0a93be7714cd5520"], ["pip-b1546ef20d98c37a"]]);
    await waitFor(() => expect(rows().length).toBe(2));
    expect((screen.getByTestId("caches-remove") as HTMLButtonElement).disabled).toBe(true);
  });

  it("keeps a cache that the daemon does not remove, and says why", async () => {
    const restore = registerMethod(`${servicesPkg}.SystemService.RemovePackageCache`, () => {
      throw new MockError("conflict", "a running sandbox uses the cache", "Stop the sandbox, and try again.");
    });
    try {
      await open();
      fireEvent.click(screen.getByTestId("caches-remove"));
      expect((await within(screen.getByTestId("caches-dialog")).findByTestId("error-note")).textContent).toContain("Stop the sandbox");
      expect(screen.queryByTestId("caches-done")).toBeNull();
      expect(rows().length).toBe(4);
    } finally {
      restore();
    }
  });

  it("shows the texts of the daemon as text", async () => {
    resetMock("xss");
    await open();
    const dialog = screen.getByTestId("caches-dialog");
    expect(dialog.querySelector("img, iframe, script, svg")).toBeNull();
    expect(dialog.textContent).not.toContain("\u202E");
  });
});
