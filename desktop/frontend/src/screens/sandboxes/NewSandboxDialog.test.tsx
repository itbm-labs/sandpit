// The base template in the "New sandbox" dialog, against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState } from "../../mock/index.ts";
import { NewSandboxDialog } from "./NewSandboxDialog.tsx";

describe("New sandbox dialog", () => {
  function open(): { dialog: HTMLElement; created: string[] } {
    const created: string[] = [];
    render(<NewSandboxDialog onClose={() => undefined} onCreated={(job) => created.push(job.id)} />);
    const dialog = screen.getByTestId("new-sandbox");
    fireEvent.change(within(dialog).getByLabelText("Mode"), { target: { value: "mountless" } });
    return { dialog, created };
  }

  async function create({ dialog, created }: ReturnType<typeof open>): Promise<unknown[]> {
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(created.length).toBe(1));
    return mockCalls("JobService.CreateSandbox").map((c) => c.args[0]);
  }

  it("uses the base template of the settings when the user selects none", async () => {
    const opened = open();
    const { dialog } = opened;
    await waitFor(() => expect((within(dialog).getByLabelText("Base template") as HTMLSelectElement).value).toBe(""));
    const calls = await create(opened);
    expect(calls.length).toBe(1);
    expect((calls[0] as { template?: string }).template).toBeUndefined();
  });

  it("creates a sandbox on the selected base template", async () => {
    const opened = open();
    const { dialog } = opened;
    await waitFor(() => expect(within(dialog).getByLabelText("Base template")).toBeTruthy());
    const base = within(dialog).getByLabelText("Base template") as HTMLSelectElement;
    expect([...base.options].map((o) => o.value)).toEqual(["", "slim", "docker", "full"]);
    fireEvent.change(base, { target: { value: "docker" } });
    expect(within(dialog).getByText(/Docker Engine/)).toBeTruthy();
    expect((dialog.querySelector("#ns-command") as HTMLTextAreaElement).value).toBe("sandpit create claude --mode mountless --template docker");
    expect(await create(opened)).toMatchObject([{ agent: "claude", mode: "mountless", template: "docker" }]);
  });

  it("offers no base template and no configuration with an older daemon", async () => {
    delete mockState().info.features;
    const opened = open();
    const { dialog } = opened;
    // The dialog has the answer of the daemon when it shows the backends.
    await waitFor(() => expect(within(dialog).getByRole("option", { name: "libkrun" })).toBeTruthy());
    expect(within(dialog).queryByLabelText("Base template")).toBeNull();
    expect(within(dialog).queryByLabelText("Your own configuration of the agent")).toBeNull();
    expect(within(dialog).queryByRole("group", { name: "Package managers" })).toBeNull();
    expect(((await create(opened))[0] as { template?: string }).template).toBeUndefined();
  });

  it("refuses a display on a base template that has none", async () => {
    const opened = open();
    const { dialog } = opened;
    await waitFor(() => expect(within(dialog).getByLabelText("Base template")).toBeTruthy());
    const base = within(dialog).getByLabelText("Base template");
    fireEvent.change(base, { target: { value: "slim" } });
    fireEvent.change(within(dialog).getByLabelText("Display"), { target: { value: "1280x800" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(document.activeElement).toBe(base));
    expect(within(dialog).getByText(/needs the base template Full/)).toBeTruthy();
    expect(mockCalls("JobService.CreateSandbox")).toEqual([]);
    fireEvent.change(base, { target: { value: "full" } });
    expect(within(dialog).queryByText(/needs the base template Full/)).toBeNull();
    expect(await create(opened)).toMatchObject([{ template: "full", display: { width: 1280, height: 800 } }]);
  });

  it("asks for package caches, and tells about the ones for all projects", async () => {
    const opened = open();
    const { dialog } = opened;
    fireEvent.change(within(dialog).getByLabelText("Mode"), { target: { value: "direct" } });
    fireEvent.change(dialog.querySelector("#ns-workspace") as HTMLInputElement, { target: { value: "/home/dev/src/webapp" } });
    fireEvent.click(await within(dialog).findByRole("checkbox", { name: "npm" }));
    expect(within(dialog).queryByText(/Only one running sandbox at a time/)).toBeNull();
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "cargo" }));
    expect(within(dialog).getByText(/Only one running sandbox at a time/)).toBeTruthy();
    fireEvent.change(within(dialog).getByLabelText("Share the caches with"), { target: { value: "all" } });
    expect(await create(opened)).toMatchObject([{ caches: ["npm", "cargo"], cache_scope: "all" }]);
  });
});
