// Rules of the checkpoints of a sandbox that do not need React: the texts of
// a checkpoint, the parts that a restore can put back, the changes between
// two states, and the patch of each file. The names, the paths and the
// patches come from the sandbox or from its workspace. The functions here
// never make HTML of them.

import { formatBytes, plural } from "../../lib/format.ts";
import { nameProblem } from "../../lib/names.ts";
import type { api } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";

/** Now is the name of the state of now in a comparison (client.CheckpointCurrent). */
export const Now = "current";

/** Choice is what a checkpoint saves or a restore puts back. */
export type Choice = "both" | "disk" | "workspace";

/** choiceLabels are the texts of the choices. */
export const choiceLabels: Record<Choice, string> = {
  both: "The disk and the workspace",
  disk: "Only the disk",
  workspace: "Only the workspace",
};

/** partsOf returns the parts of a request for a choice. */
export function partsOf(c: Choice): api.CheckpointPart[] {
  return (c === "both" ? ["disk", "workspace"] : [c]) as api.CheckpointPart[];
}

/** hasHostFiles tells if a sandbox shows the files of a folder of the host, so that a checkpoint has a copy of them. */
export function hasHostFiles(sb: Pick<api.Sandbox, "mode" | "workspace">): boolean {
  return (String(sb.mode) === "direct" || String(sb.mode) === "review") && !!sb.workspace;
}

/** restoreChoices returns what a restore of a checkpoint can put back. The first one is the default of the daemon. */
export function restoreChoices(sb: Pick<api.Sandbox, "mode" | "workspace">, cp: api.Checkpoint): Choice[] {
  const files = !!cp.workspace && hasHostFiles(sb);
  if (cp.disk && files) {
    // In review mode, the workspace has the files of the user and not of the agent.
    return String(sb.mode) === "review" ? ["disk", "workspace", "both"] : ["both", "disk", "workspace"];
  }
  return cp.disk ? ["disk"] : files ? ["workspace"] : [];
}

/** allOf returns the choice with each part of a checkpoint, for the undo of a restore. */
export function allOf(cp: api.Checkpoint): Choice {
  return cp.disk && cp.workspace ? "both" : cp.disk ? "disk" : "workspace";
}

/** nameOf returns the name of a checkpoint, or its ID. */
export function nameOf(cp: Pick<api.Checkpoint, "id" | "name">): string {
  return cleanText(cp.name || cp.id, 64);
}

/** checkpointNameProblem returns why a name is not valid for a new checkpoint, or "". An empty name is valid. */
export function checkpointNameProblem(name: string, taken: readonly api.Checkpoint[] = []): string {
  const l = name.toLowerCase();
  if (l === "latest" || l === "current" || l === "none" || l.startsWith("cp-")) {
    return "This name has a special meaning. Use another name.";
  }
  if (name !== "" && taken.some((c) => c.name === name)) {
    return "Another checkpoint of this sandbox has this name.";
  }
  return nameProblem(name);
}

const reasons: Record<string, { label: string; help: string; style: string }> = {
  manual: { label: "Yours", help: "You made this checkpoint. Sandpit never removes it.", style: "info" },
  run: { label: "Before a run", help: "Sandpit made this checkpoint before the agent started.", style: "" },
  apply: { label: "Before an apply", help: "Sandpit made this checkpoint before it applied changes to the workspace.", style: "" },
  restore: { label: "Before a restore", help: "This is the state that a restore replaced.", style: "" },
};

/** reasonOf returns the texts of the reason of a checkpoint. A reason that the app does not know shows as it is. */
export function reasonOf(cp: Pick<api.Checkpoint, "reason">): { label: string; help: string; style: string } {
  const r = String(cp.reason);
  return Object.hasOwn(reasons, r) ? reasons[r] : { label: cleanText(r, 40), help: "", style: "" };
}

/** newestFirst returns the checkpoints in the order of the list on the screen. The daemon gives the oldest first. */
export function newestFirst(list: readonly api.Checkpoint[]): api.Checkpoint[] {
  return [...list].reverse();
}

/**
 * lastRestore returns the checkpoint with the state from before the last
 * restore, or null when the user made a checkpoint after it. A restore of it
 * undoes the last restore.
 */
export function lastRestore(list: readonly api.Checkpoint[]): api.Checkpoint | null {
  const cp = list.at(-1);
  return cp && String(cp.reason) === "restore" ? cp : null;
}

/** diskText returns the size of the disk of a checkpoint, or "". */
export function diskText(cp: api.Checkpoint): string {
  return cp.disk ? formatBytes(cp.disk.bytes) : "";
}

/** filesText returns the size of the copy of the workspace, or "". */
export function filesText(cp: api.Checkpoint): string {
  return cp.workspace ? plural(cp.workspace.files, "file", "files") : "";
}

/** Part is one list of a comparison. */
export type Part = "workspace" | "review" | "disk";

/** partLabels are the names of the lists. */
export const partLabels: Record<Part, string> = { workspace: "Workspace", review: "Waits for review", disk: "Disk" };

/** partsWith returns the lists that a comparison has. */
export function partsWith(d: api.CheckpointDiff | null | undefined): Part[] {
  return (["workspace", "review", "disk"] as const).filter((p) => !!d?.[p]);
}

/** maxChanges is the most changes of one list. The daemon sends at most 2000. */
const maxChanges = 5000;

/**
 * changesOf returns the changes of a list in the form of the Changes tab, so
 * that the same tree shows them. A path of the disk loses its first "/": the
 * tree has no name for the top folder.
 */
export function changesOf(list: api.CheckpointChanges | null | undefined): api.ReviewChange[] {
  return (list?.changes ?? []).slice(0, maxChanges).map((c) => {
    const side = (size: number | null | undefined, mode: number | null | undefined, there: boolean): api.ReviewSide | null =>
      there ? { type: (c.dir ? "dir" : "file") as api.ReviewSideType, size, mode } : null;
    return {
      path: c.path.replace(/^\/+/, "") || c.path,
      kind: String(c.kind) as api.ReviewChangeKind,
      old: side(c.old_size, c.old_mode, String(c.kind) !== "added"),
      new: side(c.new_size, c.new_mode, String(c.kind) !== "deleted"),
      binary: c.binary,
      lines_added: c.lines_added,
      lines_deleted: c.lines_deleted,
    };
  });
}

const escapes: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, "\\": 92 };

/** unquote reads a path as Git writes it: a path with other characters than ASCII has quotes and octal numbers. */
export function unquote(s: string): string {
  if (s.length < 2 || !s.startsWith('"') || !s.endsWith('"')) {
    return s;
  }
  const bytes: number[] = [];
  const text = new TextEncoder().encode(s.slice(1, -1));
  for (let i = 0; i < text.length; i++) {
    if (text[i] !== 92) {
      bytes.push(text[i]);
      continue;
    }
    const octal = /^[0-3][0-7]{2}/.exec(String.fromCharCode(...text.slice(i + 1, i + 4)));
    if (octal) {
      bytes.push(Number.parseInt(octal[0], 8));
      i += 3;
    } else {
      i++;
      bytes.push(escapes[String.fromCharCode(text[i] ?? 92)] ?? text[i] ?? 92);
    }
  }
  return new TextDecoder().decode(new Uint8Array(bytes));
}

/**
 * patchesOf cuts the patch of a comparison into the patches of its files, by
 * path. A line of a file starts with a space, "+", "-" or "\", so only Git
 * writes a line that starts with "diff --git". The daemon finds no renames,
 * so the two names of such a line have the same length.
 */
export function patchesOf(patch: string | null | undefined): Map<string, string> {
  const out = new Map<string, string>();
  const start = "diff --git ";
  const text = patch ?? "";
  let at = text.startsWith(start) ? 0 : text.indexOf(`\n${start}`) + 1;
  while (text.startsWith(start, at)) {
    const next = text.indexOf(`\n${start}`, at);
    const end = next < 0 ? text.length : next + 1;
    const feed = text.indexOf("\n", at);
    const names = text.slice(at + start.length, feed < 0 ? end : feed);
    const path = unquote(names.slice(0, (names.length - 1) / 2));
    if (path.startsWith("a/")) {
      // A file that becomes a link has two patches: the removed file and
      // the new link.
      const name = path.slice(2);
      out.set(name, (out.get(name) ?? "") + text.slice(at, end));
    }
    if (next < 0) {
      break;
    }
    at = end;
  }
  return out;
}
