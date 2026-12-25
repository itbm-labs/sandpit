// The work in the clone of a sandbox in clone mode, as text. The numbers come
// from the last check of the daemon. The texts are those of the CLI
// (internal/cloneinfo).

import type { api } from "./services.ts";
import { plural } from "./format.ts";

/** listText joins the parts: "a", "a and b", "a, b and c". */
function listText(parts: readonly string[]): string {
  if (parts.length < 2) {
    return parts.join("");
  }
  return `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}`;
}

/**
 * cloneLost tells what is only on the disk of the sandbox, so that a remove
 * deletes it, or returns "".
 */
export function cloneLost(cl: api.CloneInfo): string {
  const parts: string[] = [];
  if (cl.unfetched_commits) {
    parts.push(plural(cl.unfetched_commits, "commit that is not on the host", "commits that are not on the host"));
  }
  if (cl.uncommitted_files) {
    parts.push(plural(cl.uncommitted_files, "file that is not committed", "files that are not committed"));
  }
  if (cl.stashes) {
    parts.push(plural(cl.stashes, "Git stash entry", "Git stash entries"));
  }
  return listText(parts);
}

/** cloneWork tells what the user did not take from the clone, for example "2 commits, 1 file", or returns "". */
export function cloneWork(cl: api.CloneInfo): string {
  const parts: string[] = [];
  const commits = (cl.unfetched_commits ?? 0) + (cl.unmerged_commits ?? 0);
  if (commits) {
    parts.push(plural(commits, "commit", "commits"));
  }
  if (cl.uncommitted_files) {
    parts.push(plural(cl.uncommitted_files, "file", "files"));
  }
  if (cl.stashes) {
    parts.push(plural(cl.stashes, "stash", "stashes"));
  }
  return parts.join(", ");
}

/**
 * cloneRemoveLines tells what the remove of a sandbox in clone mode deletes.
 * An older daemon does not check the clone, and gives no numbers.
 */
export function cloneRemoveLines(sb: api.Sandbox): string[] {
  const cl = sb.clone;
  if (!cl?.ready) {
    return [];
  }
  const lost = cloneLost(cl);
  const unchecked = cl.unchecked !== false;
  const lines: string[] = [];
  if (lost !== "") {
    lines.push(unchecked ? `At the last check, the clone had ${lost}. This work is lost.` : `The clone has ${lost}. This work is lost.`);
  }
  if (unchecked) {
    lines.push("Commits that are not on the host are lost.");
  }
  return lines;
}
