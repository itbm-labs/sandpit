// The Checkpoints tab, its dialogs and the undo of an apply against the mock
// services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, servicesPkg } from "../../mock/index.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { CheckpointsTab } from "./CheckpointsTab.tsx";
import { DiffTab } from "./DiffTab.tsx";

const direct = "sb-7f3a9c";
const review = "sb-2b81d0";

function sandbox(id: string): api.Sandbox {
  return structuredClone(mockState().sandboxes.find((s) => s.id === id) as api.Sandbox);
}

function show(id: string) {
  return render(
    <>
      <CheckpointsTab sandbox={sandbox(id)} busy={false} />
      <Toasts />
    </>,
  );
}

const rows = () => screen.queryAllByTestId("checkpoint-row");
const button = (name: string | RegExp) => screen.getByRole("button", { name });

describe("Checkpoints tab", () => {
  it("lists the checkpoints, the newest first", async () => {
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    expect(rows()[0].textContent).toContain("tests-green");
    expect(rows()[1].textContent).toContain("before-refactorcp-5b1f0a72Yours50.4 MiBshared1,212 files");
    expect(rows()[2].textContent).toContain("Before a run");
    expect(screen.queryByTestId("undo-restore")).toBeNull();
  });

  it("makes a checkpoint with a name", async () => {
    resetMock("demo", { opDelay: 30 });
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(screen.getByTestId("checkpoint-create"));
    const name = screen.getByLabelText("Name (optional)");
    fireEvent.change(name, { target: { value: "tests-green" } });
    expect(screen.getByTestId("checkpoint-new").textContent).toContain("Another checkpoint of this sandbox has this name.");
    expect((screen.getByTestId("checkpoint-new-ok") as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(name, { target: { value: "small" } });
    fireEvent.click(screen.getByTestId("cp-what-workspace"));
    fireEvent.click(screen.getByTestId("checkpoint-new-ok"));
    expect((await screen.findByTestId("checkpoint-work")).textContent).toContain("Sandpit makes the checkpoint");
    await waitFor(() => expect(rows().length).toBe(4));
    expect(mockCalls("SandboxService.CreateCheckpoint")[0].args).toEqual([direct, { name: "small", parts: ["workspace"] }]);
    expect(await screen.findByText("The checkpoint small is ready.")).toBeTruthy();
    expect(screen.queryByTestId("checkpoint-work")).toBeNull();
  });

  it("cancels, and shows an error of the daemon in the dialog", async () => {
    resetMock("demo", { opDelay: 60_000 });
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(screen.getByTestId("checkpoint-create"));
    fireEvent.click(screen.getByTestId("checkpoint-new-ok"));
    fireEvent.click(within(await screen.findByTestId("checkpoint-work")).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByTestId("checkpoint-work")).toBeNull());
    expect(screen.queryByTestId("error-note")).toBeNull();
    expect(rows().length).toBe(3);
    const restore = registerMethod(`${servicesPkg}.SandboxService.CreateCheckpoint`, () => {
      throw new MockError("unavailable", "the disk has too little free space", "Remove some checkpoints.");
    });
    try {
      fireEvent.click(screen.getByTestId("checkpoint-create"));
      fireEvent.click(screen.getByTestId("checkpoint-new-ok"));
      const dialog = screen.getByTestId("checkpoint-new");
      expect((await within(dialog).findByTestId("error-note")).textContent).toContain("too little free space");
    } finally {
      restore();
    }
  });

  it("shows the progress again after the user opened another tab", async () => {
    let end: (op: unknown) => void = () => undefined;
    const wait = registerMethod(`${servicesPkg}.SandboxService.Wait`, () => new Promise((resolve) => (end = resolve)));
    try {
      const first = show(direct);
      await waitFor(() => expect(rows().length).toBe(3));
      fireEvent.click(screen.getByTestId("checkpoint-create"));
      fireEvent.click(screen.getByTestId("checkpoint-new-ok"));
      await screen.findByTestId("checkpoint-work");
      first.unmount();

      // The tab of another sandbox does not show it.
      const other = show(review);
      await waitFor(() => expect(rows().length).toBe(2));
      expect(screen.queryByTestId("checkpoint-work")).toBeNull();
      other.unmount();

      show(direct);
      expect(screen.getByTestId("checkpoint-work").textContent).toContain("Sandpit makes the checkpoint");
      await waitFor(() => expect(rows().length).toBeGreaterThan(2));
      expect((screen.getByTestId("checkpoint-create") as HTMLButtonElement).disabled).toBe(true);
      end({});
      expect(await screen.findByText("The checkpoint is ready.")).toBeTruthy();
      expect(screen.queryByTestId("checkpoint-work")).toBeNull();
      expect((screen.getByTestId("checkpoint-create") as HTMLButtonElement).disabled).toBe(false);
    } finally {
      wait();
    }
  });

  it("shows the error of a restore that a cancel did not stop", async () => {
    let fail: (err: Error) => void = () => undefined;
    const wait = registerMethod(`${servicesPkg}.SandboxService.Wait`, () => new Promise((_, reject) => (fail = reject)));
    const cancel = registerMethod(`${servicesPkg}.SandboxService.CancelCheckpoint`, () => undefined);
    try {
      show(direct);
      await waitFor(() => expect(rows().length).toBe(3));
      fireEvent.click(button("Restore before-refactor"));
      fireEvent.click(screen.getByTestId("checkpoint-restore-ok"));
      fireEvent.click(within(await screen.findByTestId("checkpoint-work")).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(screen.getByTestId("checkpoint-work").textContent).toContain("Cancelling"));
      fail(new MockError("internal", "the restore of the workspace stopped after 3 files", "Try again."));
      expect((await screen.findByTestId("error-note")).textContent).toContain("stopped after 3 files");
      expect(screen.queryByTestId("checkpoint-work")).toBeNull();
    } finally {
      wait();
      cancel();
    }
  });

  it("restores a checkpoint after a question, and undoes the restore", async () => {
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(button("Restore before-refactor"));
    const effects = screen.getByTestId("restore-effects");
    expect(effects.textContent).toContain("Disk:");
    expect(effects.textContent).toContain("Sandpit stops the sandbox and starts it again");
    expect(effects.textContent).toContain("/home/dev/src/sandpit");
    expect(screen.getByTestId("checkpoint-restore").textContent).toContain("Sandpit first saves the present state");
    fireEvent.click(screen.getByTestId("cp-restore-workspace"));
    expect(effects.textContent).not.toContain("Disk:");
    fireEvent.click(screen.getByTestId("checkpoint-restore-ok"));
    expect((await screen.findByTestId("restore-result")).textContent).toContain("The sandbox is back to the checkpoint before-refactor.");
    expect(mockCalls("SandboxService.RestoreCheckpoint")[0].args).toEqual([direct, "cp-5b1f0a72", { parts: ["workspace"] }]);

    fireEvent.click(await screen.findByTestId("undo-restore"));
    fireEvent.click(screen.getByTestId("checkpoint-restore-ok"));
    await waitFor(() => expect(screen.getByTestId("restore-result").textContent).toContain("Sandpit undid the last restore."));
    // The undo puts back what the restore replaced, and no more.
    const undo = mockCalls("SandboxService.RestoreCheckpoint")[1].args;
    expect(undo[1]).toBe(mockState().checkpoints[direct][3].id);
    expect(undo[2]).toEqual({ parts: ["workspace"] });
  });

  it("puts back only the disk of a sandbox in review mode, unless the user asks for more", async () => {
    show(review);
    await waitFor(() => expect(rows().length).toBe(2));
    fireEvent.click(button("Restore first-draft"));
    expect((screen.getByTestId("cp-restore-disk") as HTMLInputElement).checked).toBe(true);
    expect(screen.getByTestId("restore-effects").textContent).toContain("the changes that wait for a review");
    expect(screen.getByTestId("restore-effects").textContent).not.toContain("Workspace:");
  });

  it("compares a checkpoint with now and with another one", async () => {
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(button("Compare before-refactor"));
    await waitFor(() => expect(screen.getByTestId("compare-workspace").textContent).toBe("Workspace 4"));
    expect(mockCalls("SandboxService.DiffCheckpoint")[0].args).toEqual([direct, "cp-5b1f0a72", "current", true]);
    // The tree has no boxes: a comparison changes nothing.
    expect(screen.queryByTestId("change-tick")).toBeNull();
    fireEvent.click(document.querySelector('[data-path="internal/policy/log.go"]') as HTMLElement);
    expect(screen.getByTestId("patch").textContent).toContain("A record with no decision is not a match.");
    fireEvent.click(screen.getByTestId("compare-disk"));
    fireEvent.click(document.querySelector('[data-path="usr/local/bin/golangci-lint"]') as HTMLElement);
    expect(screen.getByTestId("compare-path").textContent).toBe("/usr/local/bin/golangci-lint");
    expect(screen.getByTestId("compare-about").textContent).toContain("41.0 MiB");
    fireEvent.change(screen.getByTestId("compare-to"), { target: { value: "cp-2c9e7d10" } });
    await waitFor(() => expect(mockCalls("SandboxService.DiffCheckpoint").at(-1)?.args[2]).toBe("cp-2c9e7d10"));
    expect(screen.getByRole("heading", { name: "Changes after before-refactor" })).toBeTruthy();
    // Compared with an older state, the changes go back in time.
    fireEvent.change(screen.getByTestId("compare-to"), { target: { value: "cp-91c3d4e0" } });
    expect(screen.getByRole("heading", { name: "Changes back from before-refactor" })).toBeTruthy();
    fireEvent.click(button("All checkpoints"));
    expect(rows().length).toBe(3);
  });

  it("makes a new sandbox from a checkpoint", async () => {
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(button("More actions for before-refactor"));
    fireEvent.click(await screen.findByRole("menuitem", { name: "New sandbox from this checkpoint…" }));
    fireEvent.change(await screen.findByLabelText("Name (optional)"), { target: { value: "try-sqlite" } });
    // The branch follows the name until the user changes it.
    expect((screen.getByLabelText("New branch") as HTMLInputElement).value).toBe("try-sqlite");
    fireEvent.click(screen.getByTestId("fork-folder"));
    fireEvent.click(screen.getByTestId("fork-dialog-ok"));
    expect(screen.getByTestId("fork-dialog").textContent).toContain("Select a new folder or an empty folder.");
    fireEvent.click(screen.getByTestId("fork-worktree"));
    fireEvent.click(screen.getByTestId("fork-dialog-ok"));
    expect(await screen.findByText("The sandbox try-sqlite is ready.")).toBeTruthy();
    expect(mockCalls("SandboxService.Fork").map((c) => c.args)).toEqual([[direct, { name: "try-sqlite", checkpoint: "cp-5b1f0a72", worktree: "try-sqlite", start: true }]]);
  });

  it("asks for no folder when the new sandbox has its own files", async () => {
    show("sb-c4e512");
    expect(await screen.findByTestId("checkpoints-empty")).toBeTruthy();
    fireEvent.click(screen.getByTestId("fork-now"));
    expect(screen.getByTestId("fork-dialog").textContent).toContain("its own copy of the clone");
    expect(screen.queryByTestId("fork-worktree")).toBeNull();
  });

  it("deletes a checkpoint after a question", async () => {
    show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(button("More actions for tests-green"));
    fireEvent.click(await screen.findByRole("menuitem", { name: "Delete…" }));
    fireEvent.click(within(await screen.findByTestId("confirm-dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(rows().length).toBe(2));
  });

  it("tells about an old daemon", async () => {
    const restore = registerMethod(`${servicesPkg}.SandboxService.Checkpoints`, () => {
      throw new MockError("not_implemented", "this version of the daemon has no checkpoints", "Update the daemon, and start it again.");
    });
    try {
      show(direct);
      expect((await screen.findByTestId("error-note")).textContent).toContain("Update the daemon");
      expect((screen.getByTestId("checkpoint-create") as HTMLButtonElement).disabled).toBe(true);
    } finally {
      restore();
    }
  });

  it("shows the names and the paths as text", async () => {
    resetMock("xss");
    const { container } = show(direct);
    await waitFor(() => expect(rows().length).toBe(3));
    fireEvent.click(screen.getAllByRole("button", { name: /^Compare/ })[0]);
    await waitFor(() => expect(screen.getAllByTestId("change-row").length).toBeGreaterThan(5));
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect(container.textContent).not.toContain("\u202E");
  });
});

describe("Undo of an apply", () => {
  it("restores the workspace from the checkpoint of the apply", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await waitFor(() => expect(screen.getAllByTestId("change-row").length).toBeGreaterThan(3));
    const before = screen.getAllByTestId("change-row").length;
    fireEvent.click(screen.getByLabelText("Select all changes"));
    fireEvent.click(button("Apply selected"));
    fireEvent.click(within(await screen.findByTestId("confirm-dialog")).getByRole("button", { name: "Apply" }));
    fireEvent.click(await screen.findByTestId("undo-apply-open"));
    expect(screen.getByTestId("undo-apply").textContent).toContain("/home/dev/src/webapp");
    fireEvent.click(screen.getByTestId("undo-apply-ok"));
    expect((await screen.findByTestId("undo-result")).textContent).toContain("Sandpit undid the apply.");
    expect(mockCalls("SandboxService.RestoreCheckpoint")[0].args[2]).toEqual({ parts: ["workspace"] });
    await waitFor(() => expect(screen.getAllByTestId("change-row").length).toBe(before));
    expect(screen.queryByTestId("apply-result")).toBeNull();
  });
});
