// The "New sandbox" dialog against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState } from "../../mock/index.ts";
import { NewSandboxDialog } from "./NewSandboxDialog.tsx";

describe("New sandbox dialog", () => {
  function open(): { dialog: HTMLElement; created: string[] } {
    const created: string[] = [];
    render(<NewSandboxDialog onClose={() => undefined} onCreated={(_, name) => created.push(name)} />);
    const dialog = screen.getByTestId("new-sandbox");
    fireEvent.change(within(dialog).getByLabelText("Mode"), { target: { value: "mountless" } });
    return { dialog, created };
  }

  async function create({ dialog, created }: ReturnType<typeof open>): Promise<unknown[]> {
    fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(created.length).toBe(1));
    return mockCalls("SandboxService.Create").map((c) => c.args[0]);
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
    expect(await create(opened)).toMatchObject([{ agent: "claude", mode: "mountless", template: "docker" }]);
  });

  it("does not offer a base template with an older daemon", async () => {
    delete mockState().info.features;
    const opened = open();
    const { dialog } = opened;
    // The dialog has the answer of the daemon when it shows the backends.
    await waitFor(() => expect(within(dialog).getByRole("option", { name: "libkrun" })).toBeTruthy());
    expect(within(dialog).queryByLabelText("Base template")).toBeNull();
    expect(((await create(opened))[0] as { template?: string }).template).toBeUndefined();
  });

  it("refuses a display on a base template that has none", async () => {
    const opened = open();
    const { dialog } = opened;
    await waitFor(() => expect(within(dialog).getByLabelText("Base template")).toBeTruthy());
    fireEvent.change(within(dialog).getByLabelText("Base template"), { target: { value: "slim" } });
    fireEvent.change(within(dialog).getByLabelText("Display"), { target: { value: "1280x800" } });
    const button = within(dialog).getByRole("button", { name: "Create" }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(within(dialog).getByText(/needs the base template Full/)).toBeTruthy();
    fireEvent.change(within(dialog).getByLabelText("Base template"), { target: { value: "full" } });
    expect(button.disabled).toBe(false);
    expect(await create(opened)).toMatchObject([{ template: "full", display: { width: 1280, height: 800 } }]);
  });
});
