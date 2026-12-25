// The rules of the checkpoints (checkpoints.ts).

import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { demoCheckpointDiff } from "../../mock/checkpoints.ts";
import { allOf, changesOf, checkpointNameProblem, lastRestore, partsOf, partsWith, patchesOf, reasonOf, restoreChoices, unquote } from "./checkpoints.ts";
import { modeChange } from "./review.ts";

const cp = (over: Partial<api.Checkpoint> = {}): api.Checkpoint => ({
  id: "cp-1",
  created_at: "2026-12-25T10:00:00Z",
  reason: "manual" as api.CheckpointReason,
  sandbox: "box",
  sandbox_id: "sb-1",
  disk: { bytes: 1 },
  workspace: { bytes: 1, files: 1, path: "/w" },
  ...over,
});
const sandbox = (mode: string) => ({ mode: mode as api.WorkspaceMode, workspace: mode === "mountless" ? "" : "/w" });

describe("the parts of a restore", () => {
  it("start with the default of the daemon", () => {
    expect(restoreChoices(sandbox("direct"), cp())).toEqual(["both", "disk", "workspace"]);
    // In review mode, the workspace has the files of the user.
    expect(restoreChoices(sandbox("review"), cp())).toEqual(["disk", "workspace", "both"]);
    expect(restoreChoices(sandbox("review"), cp({ disk: undefined }))).toEqual(["workspace"]);
    expect(restoreChoices(sandbox("clone"), cp({ workspace: undefined }))).toEqual(["disk"]);
    expect(restoreChoices(sandbox("mountless"), cp({ disk: undefined, workspace: undefined }))).toEqual([]);
  });

  it("of an undo are all parts of the checkpoint", () => {
    expect(partsOf(allOf(cp()))).toEqual(["disk", "workspace"]);
    expect(partsOf(allOf(cp({ disk: undefined })))).toEqual(["workspace"]);
  });
});

describe("the list", () => {
  it("offers the undo only while the restore is the last change", () => {
    const restore = cp({ id: "cp-2", reason: "restore" as api.CheckpointReason });
    expect(lastRestore([cp(), restore])?.id).toBe("cp-2");
    expect(lastRestore([restore, cp()])).toBeNull();
    expect(lastRestore([])).toBeNull();
  });

  it("shows a reason of a newer daemon as text", () => {
    expect(reasonOf(cp()).label).toBe("Yours");
    expect(reasonOf(cp({ reason: "\u202Enightly" as api.CheckpointReason })).label).not.toContain("\u202E");
    expect(reasonOf(cp({ reason: "constructor" as api.CheckpointReason })).label).toBe("constructor");
  });
});

describe("checkpointNameProblem", () => {
  it("has the rules of the daemon", () => {
    expect(["", "before-refactor", "v1.2"].map((n) => checkpointNameProblem(n))).toEqual(["", "", ""]);
    for (const bad of ["latest", "Current", "none", "cp-new", "a b", "x", "-a"]) {
      expect(checkpointNameProblem(bad), bad).not.toBe("");
    }
    expect(checkpointNameProblem("good", [cp({ name: "good" })])).toContain("has this name");
  });
});

describe("the changes", () => {
  it("get the form of the Changes tab", () => {
    const d = { from: "a", to: "b", ...demoCheckpointDiff({ disk: true, workspace: true, review: false, patch: false, xss: false }) };
    expect(partsWith(d)).toEqual(["workspace", "disk"]);
    expect(changesOf(d.disk)[0]).toMatchObject({ path: "home/agent/.cache/go-build/trim.txt", kind: "added", old: null, new: { size: 11, type: "file" } });
    expect(changesOf(d.disk).at(-1)).toMatchObject({ path: "var/tmp/build", old: { type: "dir" }, new: null });
    expect(changesOf(null)).toEqual([]);
  });

  it("tell a change of the permissions", () => {
    const run = { path: "run.sh", kind: "modified" as api.CheckpointChangeKind };
    const list = changesOf({ changes: [{ ...run, old_mode: 0o644, new_mode: 0o755 }, run] });
    expect(list.map(modeChange)).toEqual(["from 0644 to 0755", ""]);
  });
});

describe("patchesOf", () => {
  it("finds the patch of each file", () => {
    const { patch, workspace } = demoCheckpointDiff({ disk: false, workspace: true, review: false, patch: true, xss: false });
    const m = patchesOf(patch);
    expect([...m.keys()]).toEqual(["internal/policy/log.go", "internal/policy/log_test.go", "docs/état.md"]);
    // Each text file of the list has its lines.
    expect(workspace?.changes?.filter((c) => !c.binary).every((c) => m.has(c.path))).toBe(true);
    expect([...m.values()].join("")).toBe(patch);
  });

  it("takes only the lines of Git for the start of a file", () => {
    const text = "diff --git a/a b.txt b/a b.txt\n--- a/a b.txt\t\n+++ b/a b.txt\t\n@@ -1 +1 @@\n-diff --git a/x b/x\n+diff --git a/y b/y\n diff --git a/z b/z\n";
    expect([...patchesOf(text).entries()]).toEqual([["a b.txt", text]]);
  });

  it("keeps the two patches of a file that becomes a link", () => {
    const head = "diff --git a/run b/run\n";
    const text = `${head}deleted file mode 100644\n--- a/run\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n${head}new file mode 120000\n--- /dev/null\n+++ b/run\n@@ -0,0 +1 @@\n+bin/run\n`;
    expect([...patchesOf(text).entries()]).toEqual([["run", text]]);
  });

  it("reads each text and ends", () => {
    const pieces = ["diff --git ", "a/x b/x", '"a/\\', '\\303"', "\n", "@@ -1 +1 @@", "+", "-", " ", '"', "\\", "\\777", "é", "\u0000"];
    let seed = 11;
    for (let i = 0; i < 500; i++) {
      let s = "";
      for (let j = 0; j < i % 24; j++) {
        seed = (seed * 1103515245 + 12345) % 2147483648;
        s += pieces[seed % pieces.length];
      }
      // Each piece of the text goes to one file at most.
      let size = 0;
      for (const [path, text] of patchesOf(s)) {
        expect(path.length).toBeLessThanOrEqual(s.length);
        size += text.length;
      }
      expect(size).toBeLessThanOrEqual(s.length);
      expect(typeof unquote(s)).toBe("string");
    }
    expect([undefined, null, "", "no patch"].map((t) => patchesOf(t).size)).toEqual([0, 0, 0, 0]);
  });
});
