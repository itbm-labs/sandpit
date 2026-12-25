// The Changes tab against the mock services. The paths and the patch come
// from the guest: the tests check that they stay text.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { startEvents } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { DiffTab } from "./DiffTab.tsx";

const review = "sb-2b81d0";

function sandbox(id: string): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return JSON.parse(JSON.stringify(sb)) as api.Sandbox;
}

async function changeRows(n: number): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.queryAllByTestId("change-row").length).toBe(n));
  return screen.queryAllByTestId("change-row");
}

describe("Changes tab", () => {
  it("lists the changes with their kinds and line counts", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    const rows = await changeRows(3);
    expect(mockCalls("SandboxService.Diff").map((c) => c.args)).toEqual([[review, null, true]]);
    expect(rows.map((r) => r.dataset.kind)).toEqual(["modified", "added", "deleted"]);
    expect(within(rows[0]).getByTestId("change-path").textContent).toBe("src/app.ts");
    expect(rows[0].textContent).toContain("Modified");
    expect(rows[0].textContent).toContain("+12 -3");
    expect(screen.getByTestId("diff-totals").textContent).toBe("3 changes: 1 added, 1 modified, 1 deleted. +52 -91 lines.");
  });

  it("applies the selected changes with the digests that it showed", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    fireEvent.click(screen.getByRole("checkbox", { name: "Select src/app.ts" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Select old/legacy.js" }));
    fireEvent.click(screen.getByRole("button", { name: "Apply selected" }));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("2 changes");
    expect(dialog.textContent).toContain("/home/dev/src/webapp");
    expect(mockCalls("SandboxService.Apply")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.getByTestId("apply-result").textContent).toContain("Applied 2 changes."));
    expect(mockCalls("SandboxService.Apply").map((c) => c.args)).toEqual([
      [
        review,
        {
          paths: ["src/app.ts", "old/legacy.js"],
          expect: [
            { path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" },
            { path: "old/legacy.js", old_digest: "sha256:dd04" },
          ],
        },
      ],
    ]);
    await changeRows(1);
  });

  it("discards a change after the user agrees", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    fireEvent.click(screen.getByRole("checkbox", { name: "Select src/new-feature.ts" }));
    fireEvent.click(screen.getByRole("button", { name: "Discard selected" }));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("You cannot undo this");
    fireEvent.click(within(dialog).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.getByTestId("apply-result").textContent).toContain("Discarded 1 change."));
    expect(mockCalls("SandboxService.Apply")[0].args).toEqual([
      review,
      { paths: ["src/new-feature.ts"], expect: [{ path: "src/new-feature.ts", new_digest: "sha256:cc03" }], discard: true },
    ]);
  });

  it("merges the changes in conflict, or replaces the host changes", async () => {
    const d = mockState().diffs[review];
    d.changes = (d.changes ?? []).map((c) => (c.path === "src/app.ts" ? { ...c, conflict: "the host file changed" } : c));
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    fireEvent.click(screen.getByRole("checkbox", { name: "Select src/app.ts" }));
    fireEvent.click(screen.getByRole("button", { name: "Apply selected" }));
    const dialog = screen.getByTestId("confirm-dialog");
    const merge = within(dialog).getByTestId<HTMLInputElement>("merge");
    const overwrite = within(dialog).getByTestId<HTMLInputElement>("overwrite");
    fireEvent.click(overwrite);
    expect([merge.checked, overwrite.checked]).toEqual([false, true]);
    fireEvent.click(merge);
    expect([merge.checked, overwrite.checked]).toEqual([true, false]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(mockCalls("SandboxService.Apply").length).toBe(1));
    const req = mockCalls("SandboxService.Apply")[0].args[1] as api.ReviewApply;
    expect([req.merge, req.overwrite]).toEqual([true, undefined]);
  });

  it("tells about the changes that are not in the list", async () => {
    const d = mockState().diffs[review];
    d.git = { changes: 9, commits: 2, commits_unknown: false, stash: false };
    d.ignored = { changes: 40, more_paths: 0, paths: [{ path: `dist${probes.img}`, changes: 40 }] };
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    const notes = screen.getAllByTestId("diff-hidden").map((n) => n.textContent);
    expect(notes.length).toBe(2);
    expect(notes[0]).toContain("2 commits in its private .git folder");
    expect(notes[1]).toContain("40 changes in ignored paths (dist<img");
  });

  it("does not apply when the user cancels", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    fireEvent.click(screen.getByRole("checkbox", { name: "Select all changes" }));
    fireEvent.click(screen.getByRole("button", { name: "Apply selected" }));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    expect(mockCalls("SandboxService.Apply")).toEqual([]);
  });

  it("shows the patch of a change as lines of text", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    fireEvent.click(screen.getByRole("button", { name: "Show the patch of src/app.ts" }));
    const pre = await screen.findByTestId("patch");
    // The patch names the digests that the tab showed, so the daemon
    // shows only the content that an apply of the same change writes.
    const shown = (mockState().diffs[review].changes ?? []).find((c) => c.path === "src/app.ts");
    const seen = [{ path: "src/app.ts", old_digest: shown?.old_digest, new_digest: shown?.new_digest }];
    expect(mockCalls("SandboxService.PatchSeen").map((c) => c.args)).toEqual([[review, ["src/app.ts"], seen, -1]]);
    expect(mockCalls("SandboxService.Patch")).toEqual([]);
    expect(pre.tagName).toBe("PRE");
    const lines = Array.from(pre.querySelectorAll(".pl"));
    expect(lines.map((l) => l.className)).toEqual(["pl meta", "pl meta", "pl hunk", "pl ctx", "pl del", "pl add", "pl add"]);
    expect(pre.textContent).toContain("+const port = 8080;");
  });

  it("shows no patch when the sandbox changed the file after the list", async () => {
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    // The daemon now has another file at src/app.ts. The tab still shows
    // the list that it loaded.
    const d = mockState().diffs[review];
    const changes = (d.changes ?? []).map((c) => (c.path === "src/app.ts" ? { ...c, new_digest: `sha256:${"9".repeat(64)}` } : c));
    mockState().diffs[review] = { ...d, changes };
    fireEvent.click(screen.getByRole("button", { name: "Show the patch of src/app.ts" }));
    expect(await screen.findByText(/Cannot load the patch/)).toBeTruthy();
    expect(screen.getByText(/not the changes of the diff that you saw/)).toBeTruthy();
    expect(screen.queryByTestId("patch")).toBeNull();
  });

  it("loads the changes again after a review event of the sandbox", async () => {
    startEvents();
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    await changeRows(3);
    mockState().diffs[review].changes = [];
    act(() => sendEvents([{ type: "review", sandbox: "codex-webapp", data: { action: "apply" } }]));
    await changeRows(0);
    expect(screen.getByTestId("diff-empty")).toBeTruthy();
    act(() => sendEvents([{ type: "review", sandbox: "claude-sandpit", data: { action: "apply" } }]));
    expect(mockCalls("SandboxService.Diff").length).toBe(2);
  });

  it("keeps the paths and the patch of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = render(<DiffTab sandbox={sandbox(review)} onUnsupported={() => undefined} />);
    const rows = await changeRows(2);
    expect(within(rows[0]).getByTestId("change-path").textContent).toBe(probes.img);
    expect(within(rows[1]).getByTestId("change-path").textContent).toBe("invoice-\uFFFDfdp.exe");
    fireEvent.click(screen.getByRole("checkbox", { name: "Select all changes" }));
    fireEvent.click(screen.getByRole("button", { name: "Show the patch of the selection" }));
    const pre = await screen.findByTestId("patch");
    expect(pre.textContent).toContain(`+${probes.iframe}`);
    expect(pre.textContent).toContain(`+${probes.script}`);
    expect(pre.textContent).toContain("+invoice-\uFFFDfdp.exe");
    expect(pre.textContent).not.toContain("\u202E");
    expect(Array.from(pre.childNodes).every((n) => n.nodeName === "SPAN")).toBe(true);
    for (const span of Array.from(pre.querySelectorAll("span"))) {
      expect(Array.from(span.childNodes).every((n) => n.nodeType === Node.TEXT_NODE)).toBe(true);
    }
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

describe("Changes tab without the review API", () => {
  it("tells the screen when the daemon answers not_implemented", async () => {
    registerMethod(`${servicesPkg}.SandboxService.Diff`, () => {
      throw new MockError("not_implemented", "review mode comes in a later version");
    });
    const onUnsupported = vi.fn();
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={onUnsupported} />);
    await waitFor(() => expect(onUnsupported).toHaveBeenCalledTimes(1));
    expect(screen.queryByTestId("error-note")).toBeNull();
  });
});
