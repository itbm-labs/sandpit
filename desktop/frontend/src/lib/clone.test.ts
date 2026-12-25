import { describe, expect, it } from "vitest";
import { cloneLost, cloneRemoveLines, cloneWork } from "./clone.ts";
import type { api } from "./services.ts";

function clone(c: Partial<api.CloneInfo>): api.CloneInfo {
  return { path: "/w", ready: true, remote: "sandpit-a", source: "/src", unchecked: false, ...c };
}

function sandbox(c: Partial<api.CloneInfo>): api.Sandbox {
  return { mode: "clone", clone: clone(c) } as api.Sandbox;
}

describe("the work of a clone", () => {
  it("tells what a remove deletes", () => {
    expect(cloneLost(clone({}))).toBe("");
    expect(cloneLost(clone({ unmerged_commits: 4 }))).toBe("");
    expect(cloneLost(clone({ unfetched_commits: 1, uncommitted_files: 2, stashes: 1 }))).toBe(
      "1 commit that is not on the host, 2 files that are not committed and 1 Git stash entry",
    );
  });

  it("tells what the user did not take", () => {
    expect(cloneWork(clone({}))).toBe("");
    expect(cloneWork(clone({ unfetched_commits: 1, unmerged_commits: 2, uncommitted_files: 1, stashes: 2 }))).toBe("3 commits, 1 file, 2 stashes");
  });

  it("makes the lines of the remove question", () => {
    expect(cloneRemoveLines({ mode: "direct" } as api.Sandbox)).toEqual([]);
    expect(cloneRemoveLines(sandbox({ ready: false }))).toEqual([]);
    expect(cloneRemoveLines(sandbox({}))).toEqual([]);
    expect(cloneRemoveLines(sandbox({ uncommitted_files: 1 }))).toEqual(["The clone has 1 file that is not committed. This work is lost."]);
    expect(cloneRemoveLines(sandbox({ uncommitted_files: 1, unchecked: true }))).toEqual([
      "At the last check, the clone had 1 file that is not committed. This work is lost.",
      "Commits that are not on the host are lost.",
    ]);
    expect(cloneRemoveLines(sandbox({ unchecked: undefined }))).toEqual(["Commits that are not on the host are lost."]);
  });
});
