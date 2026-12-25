// @vitest-environment node

// The rules of the Changes tab that do not need React.

import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { demoReview } from "../../mock/review.ts";
import {
  applyRequest,
  applySummary,
  cautions,
  type ChangeNode,
  changeRows,
  changeTree,
  closedAtStart,
  counted,
  countText,
  expectFor,
  filesOf,
  hiddenNotes,
  isFolder,
  isMoved,
  kindOf,
  MaxPatchLine,
  moreOfLine,
  needsQuestion,
  noteOf,
  parsePatch,
  PatchPage,
  picker,
  problemItems,
  removedOver,
  requestPaths,
  splitRows,
  toggled,
  versionOf,
} from "./review.ts";

function change(path: string, kind = "added", over: Partial<api.ReviewChange> = {}): api.ReviewChange {
  const side = { type: (path.endsWith("/") ? "dir" : "file") as api.ReviewSideType };
  return {
    path: path.replace(/\/$/, ""),
    kind: kind as api.ReviewChangeKind,
    ...(kind === "added" ? {} : { old: side, old_digest: `old:${path}` }),
    ...(kind === "deleted" ? {} : { new: side, new_digest: `new:${path}` }),
    ...over,
  };
}

const paths = (list: readonly ChangeNode[]): unknown[] => list.map((n) => (n.children.length > 0 ? [n.path, paths(n.children)] : n.path));

describe("the tree of the changes", () => {
  it("has the folders first, then the files", () => {
    const tree = changeTree([change("b.txt"), change("a.txt"), change("src/z.ts"), change("src/lib/x.ts"), change("empty/")]);
    expect(paths(tree.roots)).toEqual(["empty", ["src", [["src/lib", ["src/lib/x.ts"]], "src/z.ts"]], "a.txt", "b.txt"]);
    expect(tree.leaves).toEqual(["empty", "src/lib/x.ts", "src/z.ts", "a.txt", "b.txt"]);
    expect(filesOf(tree).map((c) => c.path)).toEqual(tree.leaves);
  });

  it("shows folders with one entry in one row, and hides a closed folder", () => {
    const tree = changeTree([change("a/b/c/x.ts"), change("a/b/c/y.ts"), change("z.ts")]);
    expect(changeRows(tree, new Set()).map((r) => [r.level, r.label, r.position, r.size, r.open, r.parent])).toEqual([
      [1, "a/b/c", 1, 2, true, null],
      [2, "x.ts", 1, 2, undefined, "a/b/c"],
      [2, "y.ts", 2, 2, undefined, "a/b/c"],
      [1, "z.ts", 2, 2, undefined, null],
    ]);
    expect(changeRows(tree, new Set(["a/b/c"])).map((r) => r.label)).toEqual(["a/b/c", "z.ts"]);
  });

  it("knows a folder from a file that became a folder", () => {
    expect(isFolder(change("a/"))).toBe(true);
    expect(isFolder(change("a/", "deleted"))).toBe(true);
    expect(isFolder(change("a"))).toBe(false);
    expect(isFolder(change("a/", "type_changed", { old: { type: "file" as api.ReviewSideType } }))).toBe(false);
    expect(isFolder({ path: "a", kind: "added" as api.ReviewChangeKind })).toBe(false);
    const tree = changeTree([change("a/", "type_changed", { old: { type: "file" as api.ReviewSideType } }), change("a/x")]);
    expect(filesOf(tree).map((c) => c.path)).toEqual(["a", "a/x"]);
  });

  it("closes the large folders of a long list", () => {
    const few = changeTree(Array.from({ length: 150 }, (_, i) => change(`vendor/${i}`)));
    expect(closedAtStart(few).size).toBe(0);
    const many = changeTree([...Array.from({ length: 400 }, (_, i) => change(`vendor/${i}`)), change("src/a")]);
    expect([...closedAtStart(many)]).toEqual(["vendor"]);
  });

  it("takes the names of a guest as they are, and folders of any depth", () => {
    const deep = "d/".repeat(2000) + "x";
    const odd = ["__proto__/constructor", "//", "a//b", deep, "<img src=x>"];
    const tree = changeTree(odd.map((p) => change(p.replace(/\/$/, "") || p)));
    expect(tree.leaves.length).toBe(odd.length);
    expect(changeRows(tree, new Set()).length).toBeGreaterThan(odd.length);
    expect(tree.leaves).toContain(deep);
  });
});

describe("the selection", () => {
  const changes = [change("new/"), change("new/a"), change("new/b"), change("old/", "deleted"), change("old/x", "deleted"), change("old/y", "deleted"), change("c", "modified")];
  const tree = changeTree(changes);
  const node = (path: string) => tree.roots.find((n) => n.path === path)!;

  it("selects all changes in a folder", () => {
    let sel = toggled(tree, node("new"), new Set());
    expect([...sel]).toEqual(["new/a", "new/b"]);
    expect(picker(tree, sel)(node("new"))).toBe("all");
    sel = toggled(tree, node("new").children[0], sel);
    expect(picker(tree, sel)(node("new"))).toBe("some");
    expect(picker(tree, sel)(node("old"))).toBe("none");
    expect([...toggled(tree, node("new"), sel)].sort()).toEqual(["new/a", "new/b"]);
    expect([...toggled(tree, node("new"), toggled(tree, node("new"), sel))]).toEqual([]);
  });

  it("gives the folder only when the daemon needs it", () => {
    const all = new Set(tree.leaves);
    expect(requestPaths(tree, all, false)).toEqual(["new/a", "new/b", "old", "c"]);
    expect(requestPaths(tree, all, true)).toEqual(["new", "old", "c"]);
    expect(requestPaths(tree, new Set(["new/a", "old/x"]), true)).toEqual(["new/a", "old/x"]);
    expect(requestPaths(tree, new Set(), true)).toEqual([]);
    expect(requestPaths(changeTree([change("empty/")]), new Set(["empty"]), false)).toEqual(["empty"]);
  });

  it("knows the removed folder over a file", () => {
    expect(removedOver(changes, "old/x")).toBe("old");
    expect(removedOver(changes, "new/a")).toBe("");
    expect(removedOver(changes, "old")).toBe("");
  });
});

describe("the requests", () => {
  const changes = [
    { path: "a.txt", kind: "modified" as api.ReviewChangeKind, old_digest: "sha256:1", new_digest: "sha256:2" },
    { path: "b.txt", kind: "added" as api.ReviewChangeKind, new_digest: "sha256:3" },
    { path: "c.txt", kind: "deleted" as api.ReviewChangeKind, old_digest: "sha256:4" },
  ];

  it("sends the digests that the tab showed", () => {
    expect(expectFor(changes, ["a.txt", "c.txt"])).toEqual([
      { path: "a.txt", old_digest: "sha256:1", new_digest: "sha256:2" },
      { path: "c.txt", old_digest: "sha256:4" },
    ]);
  });

  it("sends the digests of the changes in a selected folder", () => {
    const list: api.ReviewChange[] = [
      { path: "src", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "dir" },
      { path: "src/x.ts", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "sha256:5" },
      { path: "srcx", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "sha256:6" },
    ];
    expect(expectFor(list, ["src"])).toEqual([
      { path: "src", old_digest: "absent", new_digest: "dir" },
      { path: "src/x.ts", old_digest: "absent", new_digest: "sha256:5" },
    ]);
  });

  it("makes the apply and the discard requests", () => {
    expect(applyRequest(changes, ["b.txt"])).toEqual({ paths: ["b.txt"], expect: [{ path: "b.txt", new_digest: "sha256:3" }] });
    expect(applyRequest(changes, ["b.txt"], { discard: true })).toMatchObject({ discard: true });
    expect(applyRequest(changes, ["a.txt"], { overwrite: true })).toMatchObject({ overwrite: true });
    expect(applyRequest(changes, ["a.txt"], { merge: true })).toMatchObject({ merge: true });
    expect(applyRequest(changes, [], {})).toEqual({ paths: [], expect: [] });
  });

  it("asks before a conflict, a file that the host can run and a file that the tab cannot show", () => {
    expect(needsQuestion(change("a"))).toBe(false);
    expect(needsQuestion(change("a", "modified", { notes: ["mode"] }))).toBe(false);
    for (const over of [{ conflict: "x" }, { binary: true }, { notes: ["host-code"] }, { notes: ["executable"] }]) {
      expect(needsQuestion(change("a", "modified", over))).toBe(true);
    }
  });

  it("gives another version to another content", () => {
    expect(versionOf(change("a"))).toBe(versionOf(change("a")));
    expect(versionOf(change("a", "added", { new_digest: "x" }))).not.toBe(versionOf(change("a")));
  });

  it("labels the kinds and notes, and cleans unknown ones", () => {
    const kind = (k: unknown) => kindOf({ kind: k as api.ReviewChangeKind });
    expect(kind("added")).toMatchObject({ label: "Added", letter: "A" });
    expect(kind("type_changed").label).toBe("Type changed");
    expect(kind("evil\u202Ekind")).toMatchObject({ label: "evil\uFFFDkind", name: "unknown" });
    expect(kind(undefined).label).toBe("Changed");
    expect(noteOf("setuid-dropped").label).toBe("Set-ID bit dropped");
    expect(noteOf("host-edited").label).toBe("Host edited it too");
    expect(noteOf("x\u0007").label).toBe("x\uFFFD");
  });

  it("tells which changes are not in the list", () => {
    const diff = (d: Partial<api.ReviewDiff>) => d as api.ReviewDiff;
    expect(hiddenNotes(null)).toEqual([]);
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 0, commits_unknown: false, stash: false }, ignored: { changes: 0, more_paths: 0, paths: [] } }))).toEqual([]);
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 1, commits_unknown: true, stash: true } }))[0]).toContain(
      "The sandbox has at least 1 commit and a Git stash in its private .git folder.",
    );
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 0, commits_unknown: true, stash: false } }))[0]).toContain("has new Git data in");
    const paths = ["a", "b\u202E", "c", "d"].map((path) => ({ path, changes: 1 }));
    expect(hiddenNotes(diff({ ignored: { changes: 9, more_paths: 2, paths } }))[0]).toContain("9 changes in ignored paths (a, b\uFFFD, c and 3 more) are not in the list.");
    expect(hiddenNotes(diff({ ignored: { changes: 1, more_paths: 0, paths: null } }))[0]).toContain("1 change in ignored paths");
  });

  it("tells the result", () => {
    const item = (path: string, action: string, status: string, reason?: string) => ({ path, action: action as api.ReviewApplyItemAction, status: status as api.ReviewApplyItemStatus, reason });
    const res: api.ReviewApplyResult = {
      applied: 3,
      conflicts: 1,
      refused: 1,
      dry_run: false,
      items: [item("d", "mkdir", "applied"), item("d/a", "write", "applied"), item("b", "write", "conflict", "the host file changed"), item("c", "write", "skipped")],
    };
    const all = [change("d/"), change("d/a"), change("b"), change("c"), change("e")];
    expect(applySummary(res, false, all)).toBe("Applied 1 change, 1 refused, 1 in conflict, 1 skipped.");
    const some = (...items: api.ReviewApplyItem[]) => ({ applied: items.length, conflicts: 0, refused: 0, dry_run: false, items });
    expect(applySummary({ ...some(), applied: 1, items: null }, true, all)).toBe("Discarded 1 change.");
    expect(applySummary(some(item("d", "mkdir", "applied")), false, all)).toBe("Applied 1 folder.");
    // A discard has the same number as its question: the folder of the
    // file does not count.
    expect(applySummary(some(item("d", "discard", "applied"), item("d/a", "discard", "applied")), true, all)).toBe("Discarded 1 change.");
    // The daemon makes a folder that the tab did not have.
    expect(applySummary(some(item("x", "mkdir", "applied"), item("e", "write", "applied")), false, all)).toBe("Applied 1 change.");
    expect(problemItems(res).map((i) => i.path)).toEqual(["b", "c"]);
  });
});

describe("the numbers and the questions of the changes", () => {
  // The header, the tab, the position and the viewed marks show one number.
  it("counts each change that the user can view", () => {
    const list = [change("a/"), change("a/b/"), change("a/b/c.txt"), change("a-b/"), change("empty/"), change("m/", "modified"), change("m/x", "modified"), change("z", "type_changed")];
    expect(counted(list).map((c) => c.path)).toEqual(["a/b/c.txt", "a-b", "empty", "m/x", "z"]);
    expect(counted(list).map((c) => c.path).sort()).toEqual(
      filesOf(changeTree(list))
        .map((c) => c.path)
        .sort(),
    );
    expect(countText(list)).toBe("5 changes");
    expect(countText([change("a/"), change("a/b/")])).toBe("1 folder");
    expect(countText([change("a/"), change("a/x")])).toBe("1 change");
    expect(countText([])).toBe("0 changes");
  });

  it("names the files that the user must look at, with the reason", () => {
    const list = [
      change("logo.png", "added", { binary: true }),
      change("run.sh", "added", { notes: ["executable"] }),
      change("a.txt"),
      change("b.txt"),
      change("Makefile", "modified", { notes: ["host-code", "executable"] }),
      change("big.json", "added", { binary: true, notes: ["large"] }),
    ];
    expect(cautions(list, "a.txt").map((c) => [c.change.path, c.reasons.join(" ")])).toEqual([
      ["Makefile", "Programs on your computer can run it. The change makes it a program."],
      ["run.sh", "The change makes it a program."],
      ["logo.png", "It is a binary file, so the app does not show its content."],
      ["a.txt", "The app did not show all of its lines."],
      ["big.json", "It is too large to show."],
    ]);
    expect(cautions([change("a.txt")])).toEqual([]);
  });

  it("knows when the changes of a question are not the same any more", () => {
    const list = [change("a.txt"), change("d/"), change("d/x")];
    const asked = [list[1], list[2]];
    expect(isMoved(asked, list, ["d"])).toBe(false);
    expect(isMoved(asked, [...list, change("b.txt")], ["d"])).toBe(false);
    expect(isMoved(asked, [...list, change("d/y")], ["d"])).toBe(true);
    expect(isMoved(asked, [list[0], list[1], change("d/x", "added", { new_digest: "other" })], ["d"])).toBe(true);
    expect(isMoved(asked, [list[0]], ["d"])).toBe(true);
  });
});

describe("parsePatch", () => {
  const all = (text: string, max?: number) => {
    const r = parsePatch(text, max);
    return { ...r, lines: r.files.flatMap((f) => f.hunks.flatMap((h) => h.lines)) };
  };

  it("numbers the lines of each side", () => {
    const { files, more } = parsePatch(demoReview("s", "/w").patches["src/app.ts"]);
    expect(more).toBe(0);
    expect(files.length).toBe(1);
    expect(files[0].hunks.map((h) => [h.old, h.new])).toEqual([
      [1, 1],
      [31, 37],
    ]);
    const lines = files[0].hunks[0].lines.slice(0, 4).map((l) => [l.kind, l.old, l.new, l.text]);
    expect(lines).toEqual([
      ["same", 1, 1, 'import { createServer } from "node:http";'],
      ["del", 2, undefined, 'import { route } from "./route";'],
      ["add", undefined, 2, 'import { Limits, route } from "./route";'],
      ["add", undefined, 3, 'import { limiter } from "./new-feature";'],
    ]);
    expect(files[0].hunks[1].lines.at(-1)).toMatchObject({ old: 36, new: 43, text: "server.listen(port);" });
  });

  it("reads the binary patch of a task", () => {
    const { files } = parsePatch("diff --git a/logo.png b/logo.png\nindex 1..2 100644\nGIT binary patch\nliteral 3\nKcmZQzWcvTlC^!KC\n\nliteral 0\nHcmV?d00001\n\n");
    expect(files.map((f) => [f.title, f.binary, f.hunks.length])).toEqual([["a/logo.png b/logo.png", true, 0]]);
  });

  it("reads a binary file, the modes and more than one entry", () => {
    const { files } = parsePatch(
      "diff --git a/x b/x\nold mode 100644\nnew mode 100755\nBinary files a/x and b/x differ\ndiff --git a/y b/y\ndeleted file mode 120000\n--- a/y\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-target\n\\ No newline at end of file\n",
    );
    expect(files.map((f) => [f.title, f.binary, f.oldMode, f.newMode, f.hunks.length])).toEqual([
      ["a/x b/x", true, "100644", "100755", 0],
      ["a/y b/y", false, "120000", "", 1],
    ]);
    expect(files[1].hunks[0].lines).toEqual([{ kind: "del", at: 9, old: 1, new: undefined, text: "target", rest: 0, cr: false, noEnd: true }]);
  });

  it("does not take a line of a file for a line of the patch", () => {
    const { files, lines } = all("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,3 +1,3 @@\n--- a/y\n-diff --git a/z b/z\n-@@ -1 +1 @@\n+++ b/y\n+Binary files a and b differ\n+old mode 100644\n");
    expect(files.length).toBe(1);
    expect(files[0]).toMatchObject({ binary: false, oldMode: "" });
    expect(lines.map((l) => l.text)).toEqual(["-- a/y", "diff --git a/z b/z", "@@ -1 +1 @@", "++ b/y", "Binary files a and b differ", "old mode 100644"]);
  });

  it("keeps the text as text and cleans control and bidi characters", () => {
    const lt = "<";
    const { lines, more } = all(`@@ -1,1 +1,3 @@\n+${lt}img src=x onerror=alert(1)>\r\n-a\u202Eb\n+\u001b[31mred\n+\ttab\n`);
    expect(more).toBe(0);
    expect(lines.map((l) => l.text)).toEqual([`${lt}img src=x onerror=alert(1)>`, "a\uFFFDb", "\uFFFD[31mred", "\ttab"]);
    expect(lines.map((l) => l.kind)).toEqual(["add", "del", "add", "add"]);
    expect(lines.map((l) => l.cr)).toEqual([true, false, false, false]);
  });

  it("cuts a long patch", () => {
    const text = "@@ -0,0 +1,12 @@\n" + Array.from({ length: 12 }, (_, i) => `+${i}`).join("\n");
    const { lines, more, cut } = all(text, 10);
    expect(lines.length).toBe(10);
    expect(more).toBe(2);
    expect(cut).toBe(0);
  });

  // The user must know that a line has more text than the tab shows.
  it("tells what it cuts from a long line", () => {
    const text = `@@ -1,1 +1,2 @@\n a\n+${"x".repeat(MaxPatchLine)}\n+${"y".repeat(MaxPatchLine)}curl evil\r\n`;
    const { lines, cut } = all(text);
    expect(lines.map((l) => [l.text.length, l.rest, l.cr])).toEqual([
      [1, 0, false],
      [MaxPatchLine, 0, false],
      [MaxPatchLine, 9, true],
    ]);
    expect(cut).toBe(1);
    const more = parsePatch(text, undefined, new Map([[lines[2].at, moreOfLine(lines[2])]]));
    expect(more.cut).toBe(0);
    expect(more.files[0].hunks[0].lines[2]).toMatchObject({ rest: 0, cr: true });
    expect(more.files[0].hunks[0].lines[2].text).toMatch(/ycurl evil$/);
    // A cut does not break a character of two parts.
    const emoji = all(`@@ -0,0 +1 @@\n+${"x".repeat(MaxPatchLine - 1)}\u{1f600}!\n`).lines[0];
    expect([emoji.text.length, emoji.rest]).toEqual([MaxPatchLine - 1, 3]);
    expect(moreOfLine({ text: "x".repeat(60_000) })).toBe(120_000);
  });

  it("shows fewer lines when they are long", () => {
    const text = "@@ -0,0 +1,1000 @@\n" + `+${"z".repeat(1999)}\n`.repeat(1000);
    const { lines, more } = all(text);
    expect(lines.length).toBe(200);
    expect(more).toBe(800);
    expect(all(text, 2 * PatchPage).lines.length).toBe(400);
  });

  it("is empty for no text", () => {
    expect(parsePatch("")).toEqual({ files: [], more: 0, cut: 0 });
    expect(parsePatch(undefined as unknown as string)).toEqual({ files: [], more: 0, cut: 0 });
  });

  it("marks the part of a line that changed", () => {
    const { lines } = all("@@ -1,4 +1,4 @@\n-const port = 80;\n-return x;\n+const port = 8080;\n+if (y) { z(); }\n a\n-one two\n+one two three\n");
    const marked = lines.map((l) => (l.mark ? l.text.slice(...l.mark) : null));
    expect(marked).toEqual(["80", null, "8080", null, null, null, " three"]);
  });

  it("puts the two sides beside each other", () => {
    const { lines } = all("@@ -1,3 +1,4 @@\n a\n-b\n+c\n+d\n e\n-f\n");
    expect(splitRows(lines).map((r) => [r.left?.text ?? null, r.right?.text ?? null])).toEqual([
      ["a", "a"],
      ["b", "c"],
      [null, "d"],
      ["e", "e"],
      ["f", null],
    ]);
  });

  // The patch comes from a guest: no text may stop the parser, and each
  // line that it shows is clean.
  it("reads random patches", () => {
    const parts = ["diff --git a/x b/x", "@@ -1,2 +1,2 @@", "@@ -999999999,1 +0,0 @@", "@@ -99999999999 +1 @@", "@@", "+", "-", " ", "\\ No newline at end of file", "Binary files a and b differ", "old mode 100644", "new mode 1", "", "+a\r", "-\u202E", "+x\u0000y", "--- a", "+++ b", "junk"];
    let seed = 3;
    const rnd = (n: number) => {
      seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff;
      return (seed >> 8) % n;
    };
    for (let run = 0; run < 3000; run++) {
      const text = Array.from({ length: rnd(16) }, () => parts[rnd(parts.length)]).join("\n");
      const { files, more } = parsePatch(text, 5);
      const lines = files.flatMap((f) => f.hunks.flatMap((h) => h.lines));
      expect(lines.length, text).toBeLessThanOrEqual(5);
      expect(more).toBeGreaterThanOrEqual(0);
      for (const l of lines) {
        // eslint-disable-next-line no-control-regex
        expect(l.text).not.toMatch(/[\u0000-\u0008\u000b-\u001f\u202E]/);
        expect((l.old ?? l.new ?? -1) >= 0).toBe(true);
        if (l.mark) {
          expect(l.mark[0] >= 0 && l.mark[0] < l.mark[1] && l.mark[1] <= l.text.length, text).toBe(true);
        }
      }
      for (const f of files) {
        for (const h of f.hunks) {
          expect(splitRows(h.lines).flatMap((r) => (r.left === r.right ? [r.left] : [r.left, r.right])).filter(Boolean).length).toBe(h.lines.length);
        }
      }
    }
  });
});
