// The Changes tab against the mock services. The paths and the patch come
// from the guest: the tests check that they stay text.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import { startEvents } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { DiffTab } from "./DiffTab.tsx";

const review = "sb-2b81d0";

function sandbox(id = review): api.Sandbox {
  const sb = mockState().sandboxes.find((s) => s.id === id);
  if (!sb) {
    throw new Error(`no sandbox ${id}`);
  }
  return JSON.parse(JSON.stringify(sb)) as api.Sandbox;
}

function show(id = review) {
  return render(<DiffTab sandbox={sandbox(id)} onUnsupported={() => undefined} />);
}

/** rows waits for n rows of the tree. */
async function rows(n: number): Promise<HTMLElement[]> {
  await waitFor(() => expect(screen.queryAllByTestId("change-row").length).toBe(n));
  return screen.queryAllByTestId("change-row");
}

const row = (path: string) => screen.getAllByTestId("change-row").find((r) => r.dataset.path === path)!;
const tick = (path: string) => fireEvent.click(within(row(path)).getByTestId("change-tick"));
const button = (name: string) => screen.getByRole("button", { name }) as HTMLButtonElement;
const shown = () => screen.getByTestId("shown-path").textContent;
const press = (key: string, el: Element = document.body) => fireEvent.keyDown(el, { key, code: `Key${key.toUpperCase()}` });
const applied = () => mockCalls("SandboxService.Apply").map((c) => c.args[1]);

// The tree of the demo: assets (new) with logo.png, old with legacy.js,
// src with app.ts and new-feature.ts, and Makefile.
const demoRows = 8;

beforeEach(() => localStorage.clear());

describe("Changes tab", () => {
  it("shows the changes as a tree, and the first one beside it", async () => {
    show();
    const all = await rows(demoRows);
    expect(mockCalls("SandboxService.Diff").map((c) => c.args)).toEqual([[review, null, true]]);
    expect(all.map((r) => [r.getAttribute("aria-level"), within(r).getByTestId("change-path").textContent, r.dataset.kind ?? ""])).toEqual([
      ["1", "assets", "added"],
      ["2", "logo.png", "added"],
      ["1", "old", ""],
      ["2", "legacy.js", "deleted"],
      ["1", "src", ""],
      ["2", "app.ts", "modified"],
      ["2", "new-feature.ts", "added"],
      ["1", "Makefile", "modified"],
    ]);
    expect(row("src/app.ts").getAttribute("aria-label")).toBe("app.ts, modified, 9 added and 2 removed lines");
    // A folder is not a change.
    expect(screen.getByTestId("diff-totals").textContent).toMatch(/^5 changes \+\d+ -\d+$/);
    expect(shown()).toBe("assets/logo.png");
    expect(screen.getByTestId("patch-panel").textContent).toContain("This is a binary file.");
    expect(screen.getByTestId("patch-panel").textContent).toContain("18.0 KiB");
    expect(mockCalls("SandboxService.PatchSeen")).toEqual([]);
  });

  it("shows the lines of a file with their numbers", async () => {
    show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    const lines = await screen.findAllByTestId("diff-line");
    // The patch names the digests that the tab showed, so the daemon
    // shows only the content that an apply of the same change writes.
    const seen = [{ path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" }];
    expect(mockCalls("SandboxService.PatchSeen").map((c) => c.args)).toEqual([[review, ["src/app.ts"], seen, -1]]);
    expect(mockCalls("SandboxService.Patch")).toEqual([]);
    expect(lines.slice(0, 3).map((l) => l.textContent)).toEqual([
      ' import { createServer } from "node:http";',
      '-import { route } from "./route";',
      '+import { Limits, route } from "./route";',
    ]);
    expect(Array.from(lines[2].querySelectorAll<HTMLElement>(".dn")).map((n) => n.dataset.n)).toEqual([undefined, "2"]);
    expect(lines[2].querySelector(".keyword")?.textContent).toBe("import");
    expect(screen.getByTestId("patch").textContent).toContain("Lines 37 to 43");
    expect(row("src/app.ts").getAttribute("aria-current")).toBe("true");
    // The file shows again with no second call.
    fireEvent.click(row("Makefile"));
    await waitFor(() => expect(mockCalls("SandboxService.PatchSeen").length).toBe(2));
    fireEvent.click(row("src/app.ts"));
    expect(screen.getAllByTestId("diff-line").length).toBe(lines.length);
    expect(mockCalls("SandboxService.PatchSeen").length).toBe(2);
  });

  it("shows the two sides beside each other, and keeps the choice", async () => {
    const view = show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("Split"));
    const patch = screen.getByTestId("patch");
    expect(patch.dataset.view).toBe("split");
    const second = patch.querySelectorAll(".dl")[1];
    expect(Array.from(second.children).map((c) => c.textContent)).toEqual(['-import { route } from "./route";', '+import { Limits, route } from "./route";']);
    view.unmount();
    show();
    await rows(demoRows);
    expect(button("Split").getAttribute("aria-pressed")).toBe("true");
  });

  it("goes through the files with j and k, and marks them with v and x", async () => {
    show();
    await rows(demoRows);
    expect(button("Previous file").disabled).toBe(true);
    press("j");
    expect(shown()).toBe("old/legacy.js");
    press("j");
    press("k");
    expect(shown()).toBe("old/legacy.js");
    press("x");
    expect(row("old/legacy.js").getAttribute("aria-checked")).toBe("true");
    press("v");
    expect(shown()).toBe("src/app.ts");
    expect(row("old/legacy.js").getAttribute("aria-label")).toContain("viewed");
    fireEvent.click(row("old/legacy.js"));
    expect((screen.getByRole("checkbox", { name: "Viewed" }) as HTMLInputElement).checked).toBe(true);
    press("v");
    expect((screen.getByRole("checkbox", { name: "Viewed" }) as HTMLInputElement).checked).toBe(false);
    expect(shown()).toBe("old/legacy.js");
    // A key with Ctrl is for the app or the browser.
    fireEvent.keyDown(document.body, { key: "j", code: "KeyJ", ctrlKey: true });
    expect(shown()).toBe("old/legacy.js");
  });

  it("keeps the viewed marks for the same content only", async () => {
    const view = show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    fireEvent.click(screen.getByRole("checkbox", { name: "Viewed" }));
    fireEvent.click(row("Makefile"));
    fireEvent.click(screen.getByRole("checkbox", { name: "Viewed" }));
    expect(screen.getByTestId("viewed-count").textContent).toBe("2 of 5 viewed");
    view.unmount();
    const d = mockState().diffs[review];
    mockState().diffs[review] = { ...d, changes: (d.changes ?? []).map((c) => (c.path === "Makefile" ? { ...c, new_digest: "sha256:99" } : c)) };
    show();
    await rows(demoRows);
    expect(screen.getByTestId("viewed-count").textContent).toBe("1 of 5 viewed");
    expect(row("src/app.ts").className).toContain("viewed");
    expect(row("Makefile").className).not.toContain("viewed");
  });

  it("moves in the tree with the keys", async () => {
    show();
    const all = await rows(demoRows);
    expect(all.filter((r) => r.tabIndex === 0).map((r) => r.dataset.path)).toEqual(["assets/logo.png"]);
    act(() => all[1].focus());
    fireEvent.keyDown(all[1], { key: "ArrowDown" });
    expect(document.activeElement).toBe(row("old"));
    fireEvent.keyDown(row("old"), { key: "ArrowLeft" });
    expect(row("old").getAttribute("aria-expanded")).toBe("false");
    await rows(demoRows - 1);
    fireEvent.keyDown(row("old"), { key: "ArrowRight" });
    fireEvent.keyDown(row("old"), { key: "ArrowRight" });
    expect(document.activeElement).toBe(row("old/legacy.js"));
    fireEvent.keyDown(row("old/legacy.js"), { key: "ArrowLeft" });
    expect(document.activeElement).toBe(row("old"));
    fireEvent.keyDown(row("old"), { key: "End" });
    expect(document.activeElement).toBe(row("Makefile"));
    fireEvent.keyDown(row("Makefile"), { key: "Enter" });
    expect(shown()).toBe("Makefile");
    fireEvent.keyDown(row("Makefile"), { key: " " });
    expect(row("Makefile").getAttribute("aria-checked")).toBe("true");
    fireEvent.keyDown(row("Makefile"), { key: "Home" });
    fireEvent.keyDown(row("assets"), { key: "Enter" });
    expect(row("assets").getAttribute("aria-expanded")).toBe("false");
    // The file of j is in the closed folder: the folder opens.
    press("k");
    press("k");
    press("k");
    press("k");
    expect(shown()).toBe("assets/logo.png");
    expect(row("assets").getAttribute("aria-expanded")).toBe("true");
  });

  it("applies the selected changes with the digests that it showed", async () => {
    show();
    await rows(demoRows);
    expect(button("Apply selected").disabled).toBe(true);
    tick("src");
    expect(row("src/app.ts").getAttribute("aria-checked")).toBe("true");
    tick("src/new-feature.ts");
    expect(row("src").getAttribute("aria-checked")).toBe("mixed");
    tick("old/legacy.js");
    expect(screen.getByTestId("viewed-count").textContent).toBe("2 changes selected");
    fireEvent.click(button("Apply selected"));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("2 changes");
    expect(dialog.textContent).toContain("/home/dev/src/webapp");
    expect(within(dialog).queryByTestId("ask-look")).toBeNull();
    expect(applied()).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.getByTestId("apply-result").textContent).toContain("Applied 2 changes."));
    expect(applied()).toEqual([
      {
        paths: ["old/legacy.js", "src/app.ts"],
        expect: [
          { path: "old/legacy.js", old_digest: "sha256:dd04" },
          { path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" },
        ],
      },
    ]);
    // "old" is away, and "src" stays with the other file.
    await rows(demoRows - 3);
    expect(row("src").getAttribute("aria-checked")).toBe("false");
  });

  it("applies the file that shows at once, and goes to the next one", async () => {
    show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("Apply"));
    expect(screen.queryByTestId("confirm-dialog")).toBeNull();
    await waitFor(() => expect(shown()).toBe("src/new-feature.ts"));
    expect(applied()).toEqual([{ paths: ["src/app.ts"], expect: [{ path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" }] }]);
  });

  it("asks before it applies a file that the host can run, and a file that it cannot show", async () => {
    show();
    await rows(demoRows);
    fireEvent.click(button("Apply"));
    expect(screen.getByTestId("confirm-dialog").textContent).toContain("1 change");
    expect(screen.getByTestId("ask-look").textContent).toContain("assets/logo.png: It is a binary file");
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    fireEvent.click(row("Makefile"));
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("Apply"));
    expect(screen.getByTestId("ask-look").textContent).toContain("Makefile: Programs on your computer can run it.");
    expect(applied()).toEqual([]);
  });

  // An apply must write only what the user saw. The list can load again
  // while the question is open, for example after an apply in a terminal.
  it("sends the digests of the question when the list changes under it", async () => {
    startEvents();
    show();
    await rows(demoRows);
    tick("src/app.ts");
    fireEvent.click(button("Apply selected"));
    expect(screen.queryByTestId("ask-moved")).toBeNull();
    const d = mockState().diffs[review];
    mockState().diffs[review] = { ...d, changes: (d.changes ?? []).map((c) => (c.path === "src/app.ts" ? { ...c, new_digest: "sha256:bad" } : c)) };
    act(() => sendEvents([{ type: "review", sandbox: "codex-webapp", data: { action: "apply" } }]));
    expect((await screen.findByTestId("ask-moved")).textContent).toContain("Sandpit does not apply a change that you did not see.");
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(applied()).toEqual([{ paths: ["src/app.ts"], expect: [{ path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" }] }]));
  });

  // The list still has the applied changes until the daemon gives the new
  // one, so a second click would ask for a change that is not there.
  it("keeps the buttons off until the new list is there", async () => {
    show();
    await rows(demoRows);
    let answer = () => {};
    const gate = new Promise<void>((resolve) => {
      answer = resolve;
    });
    const restore = registerMethod(`${servicesPkg}.SandboxService.Diff`, async () => {
      await gate;
      return mockState().diffs[review];
    });
    onTestFinished(restore);
    fireEvent.click(row("src/app.ts"));
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("Apply"));
    await screen.findByTestId("apply-result");
    expect(shown()).toBe("src/app.ts");
    expect(button("Apply").disabled).toBe(true);
    expect(button("Discard").disabled).toBe(true);
    answer();
    await waitFor(() => expect(shown()).toBe("src/new-feature.ts"));
    await waitFor(() => expect(button("Apply").disabled).toBe(false));
  });

  it("asks before it applies a file with a line that it cut", async () => {
    mockState().patches[review]["src/app.ts"] = `@@ -1,1 +1,2 @@\n const a = 1;\n+${"/* */ ".repeat(500)}run();\n`;
    show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    const rest = await screen.findByTestId("line-rest");
    expect(rest.textContent).toContain("1,006 characters not shown");
    expect(screen.getByTestId("patch").textContent).not.toContain("run();");
    expect(screen.getByTestId("patch-cut-lines").textContent).toContain("The end of 1 long line is not shown.");
    fireEvent.click(button("Apply"));
    expect(screen.getByTestId("ask-look").textContent).toContain("src/app.ts: The app did not show all of its lines.");
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByTestId("line-rest"));
    expect(screen.getByTestId("patch").textContent).toContain("run();");
    expect(screen.queryByTestId("line-rest")).toBeNull();
    fireEvent.click(button("Apply"));
    expect(screen.queryByTestId("confirm-dialog")).toBeNull();
    await waitFor(() => expect(applied().length).toBe(1));
  });

  // An empty new folder is a change that the user can view: each number of
  // the tab counts it.
  it("shows one number for the changes with an empty new folder", async () => {
    const d = mockState().diffs[review];
    d.changes!.push({ path: "tmp", kind: "added" as api.ReviewChangeKind, new: { type: "dir" as api.ReviewSideType }, new_digest: "sha256:0d" });
    show();
    await rows(demoRows + 1);
    expect(screen.getByTestId("diff-totals").textContent).toContain("6 changes");
    expect(screen.getByTestId("viewed-count").textContent).toMatch(/^\d of 6 viewed$/);
    expect(screen.getByTestId("change-view").textContent).toContain("1 of 6");
    fireEvent.click(row("tmp"));
    expect(screen.getByTestId("patch-panel").textContent).toContain("The sandbox made this folder.");
  });

  it("asks before it applies a file while its lines are not there", async () => {
    show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    fireEvent.click(button("Apply"));
    expect(screen.getByTestId("confirm-dialog")).toBeTruthy();
    expect(applied()).toEqual([]);
  });

  it("applies a change in conflict only with the answer of the user", async () => {
    const d = mockState().diffs[review];
    (d.changes ?? []).find((c) => c.path === "src/app.ts")!.conflict = "the host file changed after the sandbox read it";
    show();
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    expect(screen.getByTestId("change-conflict").textContent).toContain("the host file changed");
    expect(row("src/app.ts").getAttribute("aria-label")).toContain("conflict");
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("Apply"));
    fireEvent.click(screen.getByTestId("overwrite"));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(applied()).toMatchObject([{ paths: ["src/app.ts"], overwrite: true }]));
  });

  it("does not offer to apply a change that the daemon refuses", async () => {
    const d = mockState().diffs[review];
    (d.changes ?? []).find((c) => c.path === "assets/logo.png")!.refused = "the link goes out of the workspace";
    show();
    await rows(demoRows);
    expect(screen.getByTestId("change-refused").textContent).toContain("the link goes out of the workspace");
    expect(button("Apply").disabled).toBe(true);
    expect(button("Discard").disabled).toBe(false);
  });

  it("discards a folder after the user agrees", async () => {
    show();
    await rows(demoRows);
    tick("assets");
    fireEvent.click(button("Discard selected"));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("Sandpit removes 1 change from the sandbox.");
    expect(within(dialog).queryByTestId("ask-look")).toBeNull();
    expect(dialog.textContent).toContain("You cannot undo this");
    fireEvent.click(within(dialog).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.getByTestId("apply-result").textContent).toContain("Discarded 1 change."));
    expect(applied()).toEqual([
      {
        paths: ["assets"],
        expect: [
          { path: "assets", old_digest: "absent", new_digest: "sha256:f007" },
          { path: "assets/logo.png", new_digest: "sha256:f008" },
        ],
        discard: true,
      },
    ]);
  });

  it("merges the changes in conflict, or replaces the host changes", async () => {
    const d = mockState().diffs[review];
    d.changes = (d.changes ?? []).map((c) => (c.path === "src/app.ts" ? { ...c, conflict: "the host file changed" } : c));
    show();
    await rows(demoRows);
    tick("src/app.ts");
    const ask = () => {
      fireEvent.click(button("Apply selected"));
      const dialog = within(screen.getByTestId("confirm-dialog"));
      return { dialog, merge: dialog.getByTestId<HTMLInputElement>("merge"), overwrite: dialog.getByTestId<HTMLInputElement>("overwrite") };
    };
    let q = ask();
    fireEvent.click(q.overwrite);
    expect([q.merge.checked, q.overwrite.checked]).toEqual([false, true]);
    fireEvent.click(q.merge);
    expect([q.merge.checked, q.overwrite.checked]).toEqual([true, false]);
    // A new question starts with no mark.
    fireEvent.click(q.dialog.getByRole("button", { name: "Cancel" }));
    q = ask();
    expect([q.merge.checked, q.overwrite.checked]).toEqual([false, false]);
    fireEvent.click(q.merge);
    fireEvent.click(q.dialog.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(applied().length).toBe(1));
    const req = applied()[0] as api.ReviewApply;
    expect([req.merge, req.overwrite]).toEqual([true, undefined]);
  });

  it("tells about the changes that are not in the list", async () => {
    const d = mockState().diffs[review];
    d.git = { changes: 9, commits: 2, commits_unknown: false, stash: false };
    d.ignored = { changes: 40, more_paths: 0, paths: [{ path: `dist${probes.img}`, changes: 40 }] };
    show();
    await rows(demoRows);
    const notes = screen.getAllByTestId("diff-hidden").map((n) => n.textContent);
    expect(notes.length).toBe(2);
    expect(notes[0]).toContain("2 commits in its private .git folder");
    expect(notes[1]).toContain("40 changes in ignored paths (dist<img");
  });

  it("discards a file of a removed folder only with the folder", async () => {
    const d = mockState().diffs[review];
    d.changes!.splice(3, 0, { path: "old", kind: "deleted" as api.ReviewChangeKind, old: { type: "dir" as api.ReviewSideType }, old_digest: "sha256:01" });
    show();
    await rows(demoRows);
    fireEvent.click(row("old/legacy.js"));
    expect(button("Discard").disabled).toBe(true);
    expect(button("Discard").title).toContain("removed the folder old");
    tick("old/legacy.js");
    fireEvent.click(button("Discard selected"));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(applied()).toMatchObject([{ paths: ["old"], discard: true }]));
  });

  it("does not apply when the user cancels", async () => {
    show();
    await rows(demoRows);
    const all = screen.getByRole("checkbox", { name: "Select all changes" }) as HTMLInputElement;
    fireEvent.click(all);
    expect(screen.getAllByTestId("change-row").every((r) => r.getAttribute("aria-checked") === "true")).toBe(true);
    fireEvent.click(button("Apply selected"));
    expect(screen.getByTestId("ask-look").textContent).toContain("Makefile");
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    expect(applied()).toEqual([]);
    fireEvent.click(all);
    expect(button("Apply selected").disabled).toBe(true);
  });

  it("shows no lines when the sandbox changed the file after the list", async () => {
    show();
    await rows(demoRows);
    // The daemon now has another file at src/app.ts. The tab still shows
    // the list that it loaded.
    const d = mockState().diffs[review];
    const changes = (d.changes ?? []).map((c) => (c.path === "src/app.ts" ? { ...c, new_digest: `sha256:${"9".repeat(64)}` } : c));
    mockState().diffs[review] = { ...d, changes };
    fireEvent.click(row("src/app.ts"));
    expect(await screen.findByText(/Cannot load the lines of this change/)).toBeTruthy();
    expect(screen.getByText(/not the changes of the diff that you saw/)).toBeTruthy();
    expect(screen.queryByTestId("patch")).toBeNull();
    fireEvent.click(button("Load the changes again"));
    expect((await screen.findAllByTestId("diff-line")).length).toBeGreaterThan(3);
    expect(shown()).toBe("src/app.ts");
  });

  it("shows a long file in steps", async () => {
    const lines = Array.from({ length: 4500 }, (_, i) => `+line ${i}`).join("\n");
    mockState().patches[review]["src/new-feature.ts"] = `--- /dev/null\n+++ b/src/new-feature.ts\n@@ -0,0 +1,4500 @@\n${lines}\n`;
    show();
    await rows(demoRows);
    fireEvent.click(row("src/new-feature.ts"));
    const more = await screen.findByTestId("patch-more");
    expect(screen.getAllByTestId("diff-line").length).toBe(2000);
    expect(screen.getByText("2,500 lines not shown.")).toBeTruthy();
    // The user did not see all lines, so the app asks.
    fireEvent.click(button("Apply"));
    fireEvent.click(within(screen.getByTestId("confirm-dialog")).getByRole("button", { name: "Cancel" }));
    fireEvent.click(more);
    expect(screen.getAllByTestId("diff-line").length).toBe(4000);
  }, 20_000);

  it("copies the patch", async () => {
    const copy = vi.fn(() => true);
    Object.defineProperty(document, "execCommand", { value: copy, configurable: true });
    show();
    render(<Toasts />);
    await rows(demoRows);
    fireEvent.click(row("src/app.ts"));
    await screen.findAllByTestId("diff-line");
    fireEvent.click(button("More actions for this change"));
    fireEvent.click(screen.getByRole("menuitem", { name: "Copy the patch" }));
    expect(copy).toHaveBeenCalledWith("copy");
    expect(screen.getByText("The patch is in the clipboard.")).toBeTruthy();
    expect(document.querySelector("body > textarea")).toBeNull();
  });

  it("loads the changes again after a review event of the sandbox", async () => {
    startEvents();
    show();
    await rows(demoRows);
    mockState().diffs[review].changes = [];
    act(() => sendEvents([{ type: "review", sandbox: "codex-webapp", data: { action: "apply" } }]));
    await rows(0);
    expect(screen.getByTestId("diff-empty")).toBeTruthy();
    act(() => sendEvents([{ type: "review", sandbox: "claude-sandpit", data: { action: "apply" } }]));
    expect(mockCalls("SandboxService.Diff").length).toBe(2);
  });

  it("tells that the sandbox made new changes", async () => {
    const sb = sandbox();
    const view = render(<DiffTab sandbox={sb} onUnsupported={() => undefined} />);
    await rows(demoRows);
    expect(screen.queryByTestId("diff-stale")).toBeNull();
    const d = mockState().diffs[review];
    mockState().diffs[review] = { ...d, changes: [...(d.changes ?? []), { path: "z.txt", kind: "added" as api.ReviewChangeKind, new: { type: "file" as api.ReviewSideType } }] };
    view.rerender(<DiffTab sandbox={{ ...sb, review: { pending: 7, files: 6 } }} onUnsupported={() => undefined} />);
    fireEvent.click(within(screen.getByTestId("diff-stale")).getByRole("button", { name: "Show the new changes" }));
    await rows(demoRows + 1);
    expect(screen.queryByTestId("diff-stale")).toBeNull();
  });

  it("keeps the paths and the patch of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = show();
    // The first probe has a "/": "<img … >" is a folder and a file.
    await waitFor(() => expect(screen.getAllByTestId("change-row").length).toBeGreaterThan(1));
    const names = screen.getAllByTestId("change-row").map((r) => r.title);
    expect(names).toContain(probes.img);
    expect(names).toContain("invoice-\uFFFDfdp.exe");
    fireEvent.click(row(probes.img));
    const patch = await screen.findByTestId("patch");
    expect(shown()).toBe(probes.img);
    expect(patch.textContent).toContain(`+${probes.iframe}`);
    expect(patch.textContent).toContain(`+${probes.script}`);
    expect(patch.textContent).toContain("+invoice-\uFFFDfdp.exe");
    expect(patch.textContent).not.toContain("\u202E");
    expect(Array.from(patch.querySelectorAll("*")).every((n) => ["DIV", "SPAN"].includes(n.nodeName))).toBe(true);
    expect(container.querySelector("img, iframe, script, svg")).toBeNull();
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});

describe("Changes tab without the review API", () => {
  it("tells the screen when the daemon answers not_implemented", async () => {
    const restore = registerMethod(`${servicesPkg}.SandboxService.Diff`, () => {
      throw new MockError("not_implemented", "review mode comes in a later version");
    });
    const onUnsupported = vi.fn();
    render(<DiffTab sandbox={sandbox(review)} onUnsupported={onUnsupported} />);
    await waitFor(() => expect(onUnsupported).toHaveBeenCalledTimes(1));
    expect(screen.queryByTestId("error-note")).toBeNull();
    restore();
  });
});
