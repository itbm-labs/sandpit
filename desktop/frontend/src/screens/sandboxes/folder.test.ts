import { describe, expect, it } from "vitest";
import type { Folder } from "../../lib/services.ts";
import { folderNote } from "./folder.ts";

const folder = (over: Partial<Folder>): Folder => ({ path: "/w", state: "ok" as Folder["state"], repo: "/w", home: false, ...over });

describe("folderNote", () => {
  it("tells about a folder that the sandbox cannot use", () => {
    expect(folderNote(null, "direct", false)).toBeNull();
    expect(folderNote(folder({ state: "unknown" as never }), "clone", false)).toBeNull();
    expect(folderNote(folder({ state: "missing" as never }), "direct", false)?.text).toContain("does not exist");
    expect(folderNote(folder({ state: "file" as never }), "direct", false)?.text).toContain("is a file");
    expect(folderNote(folder({ state: "unreadable" as never }), "direct", false)?.text).toContain("cannot read");
  });

  it("knows what the mode needs of a Git repository", () => {
    expect(folderNote(folder({}), "clone", false)).toBeNull();
    expect(folderNote(folder({ repo: "" }), "direct", false)).toBeNull();
    expect(folderNote(folder({ repo: "" }), "clone", false)?.text).toContain("The mode Clone needs a Git repository");
    expect(folderNote(folder({ repo: "/" }), "clone", false)).toMatchObject({ useRepo: true });
    expect(folderNote(folder({ repo: "" }), "direct", true)?.text).toContain("A new worktree needs a Git repository");
    expect(folderNote(folder({ repo: "/" }), "direct", true)).toBeNull();
    expect(folderNote(folder({ repo: "/" }), "review", false)).toMatchObject({ useRepo: true });
  });

  it("lets a task run in each folder of a repository", () => {
    expect(folderNote(folder({ repo: "/" }), "task", false)).toBeNull();
    expect(folderNote(folder({ repo: "" }), "task", false)?.text).toContain("A task needs a Git repository");
    expect(folderNote(folder({ state: "missing" as never }), "task", false)?.text).toContain("does not exist");
  });

  it("warns about the home folder when the agent can change it", () => {
    expect(folderNote(folder({ home: true, repo: "" }), "direct", false)?.text).toContain("home folder");
    expect(folderNote(folder({ home: true, repo: "" }), "review", false)).toBeNull();
  });
});
