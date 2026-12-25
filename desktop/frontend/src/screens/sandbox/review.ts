// Rules of the Changes tab that do not need React: the tree of the
// changes, the selection, the marks of the files that the user viewed, and
// the lines of a patch. The paths and the patches come from a guest. The
// functions here give text only, and never make HTML of it.

import type { api } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";

/** PatchPage is the number of lines of a patch that the tab shows first, and adds with each "Show more lines". */
export const PatchPage = 2000;

/** MaxPatchLine is the most characters of one patch line that the tab shows. */
export const MaxPatchLine = 2000;

/** isFolder tells if a change is only a folder: the host and the sandbox have a folder or nothing at the path. */
export function isFolder(c: api.ReviewChange): boolean {
  const dir = "dir" as api.ReviewSideType;
  return (!!c.old || !!c.new) && (!c.old || c.old.type === dir) && (!c.new || c.new.type === dir);
}

/** ChangeNode is a file or a folder of the tree. */
export interface ChangeNode {
  /** path is relative to the workspace. */
  path: string;
  name: string;
  /** change is null for a folder that only holds changes. */
  change: api.ReviewChange | null;
  children: ChangeNode[];
  /** from and to are the place of the node in ChangeTree.leaves. */
  from: number;
  to: number;
}

/** ChangeTree is the tree of the changes. */
export interface ChangeTree {
  roots: ChangeNode[];
  /**
   * leaves are the paths of the changes that have no changes in them, in
   * the order of the tree. The selection is a set of these paths.
   */
  leaves: string[];
}

/** MaxDepth is the most levels of the tree. The names of the folders under them are a part of the name of a file. */
const MaxDepth = 64;

/**
 * changeTree returns the changes as a tree: the folders first, then the
 * files, by name.
 */
export function changeTree(changes: readonly api.ReviewChange[]): ChangeTree {
  const nodes = new Map<string, ChangeNode>();
  const tree: ChangeTree = { roots: [], leaves: [] };
  for (const c of changes) {
    let list = tree.roots;
    let start = 0;
    for (let depth = 1; ; depth++) {
      const slash = depth < MaxDepth ? c.path.indexOf("/", start) : -1;
      const path = slash < 0 ? c.path : c.path.slice(0, slash);
      let n = nodes.get(path);
      if (!n) {
        n = { path, name: path.slice(start), change: null, children: [], from: 0, to: 0 };
        nodes.set(path, n);
        list.push(n);
      }
      if (slash < 0) {
        n.change = c;
        break;
      }
      list = n.children;
      start = slash + 1;
    }
  }
  const group = (n: ChangeNode) => (n.children.length > 0 || (n.change && isFolder(n.change)) ? 0 : 1);
  const finish = (list: ChangeNode[]) => {
    list.sort((a, b) => group(a) - group(b) || (a.name < b.name ? -1 : 1));
    for (const n of list) {
      n.from = tree.leaves.length;
      if (n.children.length > 0) {
        finish(n.children);
      } else {
        tree.leaves.push(n.path);
      }
      n.to = tree.leaves.length;
    }
  };
  finish(tree.roots);
  return tree;
}

/** ChangeRow is a line of the tree. */
export interface ChangeRow {
  node: ChangeNode;
  /** label is the name, or more than one folder for folders with one entry, as "src/lib". */
  label: string;
  level: number;
  position: number;
  size: number;
  parent: string | null;
  /** open is undefined for a node with no children. */
  open: boolean | undefined;
}

/** changeRows returns the lines of the tree. closed are the paths of the closed folders. */
export function changeRows(tree: ChangeTree, closed: ReadonlySet<string>): ChangeRow[] {
  const rows: ChangeRow[] = [];
  const add = (list: readonly ChangeNode[], level: number, parent: string | null) => {
    list.forEach((first, i) => {
      let node = first;
      let label = node.name;
      while (node.children.length === 1 && node.children[0].children.length > 0 && !(node.change && !isFolder(node.change))) {
        node = node.children[0];
        label += `/${node.name}`;
      }
      const open = node.children.length > 0 ? !closed.has(node.path) : undefined;
      rows.push({ node, label, level, position: i + 1, size: list.length, parent, open });
      if (open) {
        add(node.children, level + 1, node.path);
      }
    });
  };
  add(tree.roots, 1, null);
  return rows;
}

/** BigFolder is the number of files from which a folder of a large list starts closed. */
const BigFolder = 100;
const BigList = 300;

/** closedAtStart returns the folders that start closed, so that one large folder does not hide the other changes. */
export function closedAtStart(tree: ChangeTree): Set<string> {
  const closed = new Set<string>();
  const add = (n: ChangeNode) => {
    if (n.children.length > 0) {
      if (n.to - n.from >= BigFolder) {
        closed.add(n.path);
      }
      n.children.forEach(add);
    }
  };
  if (tree.leaves.length >= BigList) {
    tree.roots.forEach(add);
  }
  return closed;
}

/** filesOf returns the changes that the user can view one after the other, in the order of the tree. */
export function filesOf(tree: ChangeTree): api.ReviewChange[] {
  const out: api.ReviewChange[] = [];
  const add = (n: ChangeNode) => {
    if (n.change && (n.children.length === 0 || !isFolder(n.change))) {
      out.push(n.change);
    }
    n.children.forEach(add);
  };
  tree.roots.forEach(add);
  return out;
}

/** foldersOver returns the paths of the folders over a path, the outermost first. */
export function foldersOver(path: string): string[] {
  const out: string[] = [];
  for (let i = path.indexOf("/"); i >= 0; i = path.indexOf("/", i + 1)) {
    out.push(path.slice(0, i));
  }
  return out;
}

export type Picked = "all" | "some" | "none";

/** picker returns a function that tells if all, some or none of the changes in a node are in the selection. */
export function picker(tree: ChangeTree, selected: ReadonlySet<string>): (n: ChangeNode) => Picked {
  // before[i] is the number of the selected leaves before the leaf i.
  const before = new Uint32Array(tree.leaves.length + 1);
  tree.leaves.forEach((p, i) => {
    before[i + 1] = before[i] + (selected.has(p) ? 1 : 0);
  });
  return (n) => {
    const picked = before[n.to] - before[n.from];
    return picked === 0 ? "none" : picked === n.to - n.from ? "all" : "some";
  };
}

/** toggled returns the selection with all changes in a node, or with none of them when all were selected. */
export function toggled(tree: ChangeTree, n: Pick<ChangeNode, "from" | "to">, selected: ReadonlySet<string>): Set<string> {
  const leaves = tree.leaves.slice(n.from, n.to);
  const next = new Set(selected);
  if (leaves.every((p) => next.has(p))) {
    leaves.forEach((p) => next.delete(p));
  } else {
    leaves.forEach((p) => next.add(p));
  }
  return next;
}

/**
 * requestPaths returns the paths of ReviewApply for a selection. The path of a
 * folder selects each change in it, so the function gives it only when
 * the whole folder is selected and the daemon needs it: to discard a
 * folder, to remove one, or to change its mode. The daemon makes the new
 * folders of a file itself.
 */
export function requestPaths(tree: ChangeTree, selected: ReadonlySet<string>, discard: boolean): string[] {
  const picked = picker(tree, selected);
  const out: string[] = [];
  const add = (n: ChangeNode) => {
    if (n.children.length === 0) {
      if (selected.has(n.path)) {
        out.push(n.path);
      }
      return;
    }
    const whole = n.change && (discard || n.change.kind !== ("added" as api.ReviewChangeKind));
    if (whole && picked(n) === "all") {
      out.push(n.path);
      return;
    }
    n.children.forEach(add);
  };
  tree.roots.forEach(add);
  return out;
}

/** changesAt returns the changes that some paths of a request select: the paths and all in them. */
export function changesAt(changes: readonly api.ReviewChange[], paths: readonly string[]): api.ReviewChange[] {
  const set = new Set(paths);
  const under = (path: string) => {
    for (let i = path.indexOf("/"); i >= 0; i = path.indexOf("/", i + 1)) {
      if (set.has(path.slice(0, i))) {
        return true;
      }
    }
    return false;
  };
  return changes.filter((c) => set.has(c.path) || under(c.path));
}

/** expectFor returns the expect items of ReviewApply and of PatchSeen: the digests that the app showed. The daemon refuses a change that is not the same any more. */
export function expectFor(changes: readonly api.ReviewChange[], paths: readonly string[]): api.ReviewExpect[] {
  return changesAt(changes, paths).map((c) => {
    const e: api.ReviewExpect = { path: c.path };
    if (c.old_digest) {
      e.old_digest = c.old_digest;
    }
    if (c.new_digest) {
      e.new_digest = c.new_digest;
    }
    return e;
  });
}

/** applyRequest returns the ReviewApply of some paths. */
export function applyRequest(changes: readonly api.ReviewChange[], paths: readonly string[], opts: { discard?: boolean; overwrite?: boolean } = {}): api.ReviewApply {
  const req: api.ReviewApply = { paths: [...paths], expect: expectFor(changes, paths) };
  if (opts.discard) {
    req.discard = true;
  }
  if (opts.overwrite) {
    req.overwrite = true;
  }
  return req;
}

/** removedOver returns the removed folder over a path, or "". The daemon discards a file in such a folder only with the folder. */
export function removedOver(changes: readonly api.ReviewChange[], path: string): string {
  const over = new Set(foldersOver(path));
  return changes.find((c) => over.has(c.path) && c.kind === ("deleted" as api.ReviewChangeKind))?.path ?? "";
}

/** versionOf names the content of a change. A viewed mark and a loaded patch are only for one version. */
export function versionOf(c: api.ReviewChange): string {
  return `${c.path}\u0000${c.old_digest ?? ""}\u0000${c.new_digest ?? ""}`;
}

/** codeNotes are the notes of a change that a program on the host can run. */
const codeNotes = ["host-code", "executable"];

/** needsQuestion tells if the app asks before it applies one change that the user sees. */
export function needsQuestion(c: api.ReviewChange): boolean {
  return !!c.conflict || !!c.binary || (c.notes ?? []).some((n) => codeNotes.includes(n));
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

/** kindLabels are the labels of the kinds of change. */
const kindLabels: Record<string, string> = {
  added: "Added",
  modified: "Modified",
  deleted: "Deleted",
  type_changed: "Type changed",
};

/** kindStyles are the badge styles of the kinds of change. */
const kindStyles: Record<string, string> = {
  added: "ok",
  modified: "info",
  deleted: "bad",
  type_changed: "warn",
};

const kindLetters: Record<string, string> = { added: "A", modified: "M", deleted: "D", type_changed: "T" };

const noteLabels: Record<string, string> = {
  mode: "Mode changed",
  executable: "Executable",
  "setuid-dropped": "Set-ID bit dropped",
  "host-code": "Host code",
  large: "Large",
};

const noteHelp: Record<string, string> = {
  mode: "The change sets other permissions.",
  executable: "The change makes the file a program.",
  "setuid-dropped": "Sandpit does not copy the set-user-ID or the set-group-ID bit.",
  "host-code": "Programs on your computer can run this file, for example a build tool or an editor. Read it before you apply it.",
  large: "The file is too large to show.",
};

/** kindOf returns the label, the letter and the style of a kind of change. An unknown kind shows cleaned. */
export function kindOf(c: Pick<api.ReviewChange, "kind">): { label: string; letter: string; style: string; name: string } {
  const k = str(c.kind);
  if (!Object.hasOwn(kindLabels, k)) {
    return { label: cleanText(k, 20) || "Changed", letter: "?", style: "", name: "unknown" };
  }
  return { label: kindLabels[k], letter: kindLetters[k], style: kindStyles[k], name: k };
}

/** noteOf returns the label and the help of a note of a change. An unknown note shows cleaned. */
export function noteOf(note: unknown): { label: string; help: string } {
  const n = str(note);
  return Object.hasOwn(noteLabels, n) ? { label: noteLabels[n], help: noteHelp[n] } : { label: cleanText(n, 30), help: "" };
}

/** DiffLine is one line of a patch, as cleaned text. */
export interface DiffLine {
  kind: "same" | "add" | "del";
  /** old and new are the line numbers on the host and in the sandbox. */
  old?: number;
  new?: number;
  text: string;
  /** cr tells that the line ends with a carriage return. */
  cr: boolean;
  /** noEnd tells that the file has no line feed after the line. */
  noEnd?: boolean;
  /** mark is the part of the line that is not in the line on the other side. */
  mark?: [start: number, end: number];
}

/** Hunk is one place of a file with changes. */
export interface Hunk {
  /** old and new are the numbers of the first line on each side. */
  old: number;
  new: number;
  lines: DiffLine[];
}

/** FilePatch is the patch of one entry. */
export interface FilePatch {
  /** title is the line of the patch that names the entry. */
  title: string;
  hunks: Hunk[];
  oldMode: string;
  newMode: string;
  binary: boolean;
}

/** clipped cleans one line and cuts it. Control and bidi characters become U+FFFD, and tabs stay. */
function clipped(s: string): string {
  return cleanText(s, { max: MaxPatchLine, multiline: true });
}

/**
 * parsePatch reads the patch of the daemon (internal/review/patch.go). At
 * most maxLines lines of the files come back. more is the number of the
 * lines after them.
 */
export function parsePatch(text: string, maxLines = PatchPage): { files: FilePatch[]; more: number } {
  const files: FilePatch[] = [];
  let file: FilePatch | null = null;
  let hunk: Hunk | null = null;
  let oldLine = 0;
  let newLine = 0;
  let shown = 0;
  let more = 0;
  const start = (title: string): FilePatch => {
    file = { title, hunks: [], oldMode: "", newMode: "", binary: false };
    hunk = null;
    files.push(file);
    return file;
  };
  const raw = typeof text === "string" && text !== "" ? text.split("\n") : [];
  if (raw.at(-1) === "") {
    raw.pop();
  }
  for (const line of raw) {
    const h = /^@@ -(\d{1,9})(?:,\d{1,9})? \+(\d{1,9})(?:,\d{1,9})? @@/.exec(line);
    if (h) {
      const f: FilePatch = file ?? start("");
      oldLine = Number(h[1]);
      newLine = Number(h[2]);
      hunk = { old: oldLine, new: newLine, lines: [] };
      if (shown < maxLines) {
        f.hunks.push(hunk);
      }
      continue;
    }
    if (line.startsWith("diff --git ")) {
      start(clipped(line.slice(11)));
      continue;
    }
    const sign = line[0];
    if (hunk && (sign === " " || sign === "+" || sign === "-" || line === "")) {
      const kind = sign === "+" ? "add" : sign === "-" ? "del" : "same";
      const n = { old: kind === "add" ? undefined : oldLine++, new: kind === "del" ? undefined : newLine++ };
      if (shown >= maxLines) {
        more++;
        continue;
      }
      shown++;
      const cr = line.endsWith("\r");
      hunk.lines.push({ kind, ...n, text: clipped(line.slice(1, cr ? -1 : undefined)), cr });
      continue;
    }
    if (hunk && sign === "\\") {
      const last: DiffLine | undefined = (hunk as Hunk).lines.at(-1);
      if (last && more === 0) {
        last.noEnd = true;
      }
      continue;
    }
    if (hunk) {
      continue;
    }
    const f: FilePatch = file ?? start("");
    const mode = /^(old|new|new file|deleted file) mode ([0-7]{3,6})$/.exec(line);
    if (mode) {
      f[mode[1] === "old" || mode[1] === "deleted file" ? "oldMode" : "newMode"] = mode[2];
    } else if (line.startsWith("Binary files ")) {
      f.binary = true;
    }
  }
  for (const f of files) {
    f.hunks.forEach(markLines);
  }
  return { files, more };
}

/** runs calls fn with each run of removed lines and the run of added lines after it. */
function runs(lines: readonly DiffLine[], fn: (del: DiffLine[], add: DiffLine[]) => void, same: (l: DiffLine) => void = () => {}): void {
  let i = 0;
  while (i < lines.length) {
    if (lines[i].kind === "same") {
      same(lines[i]);
      i++;
      continue;
    }
    const del: DiffLine[] = [];
    const add: DiffLine[] = [];
    while (i < lines.length && lines[i].kind === "del") {
      del.push(lines[i++]);
    }
    while (i < lines.length && lines[i].kind === "add") {
      add.push(lines[i++]);
    }
    fn(del, add);
  }
}

const inWord = /[\w\u0080-\uffff]/;

/** markLines marks the parts of the changed lines that are different. Two lines with little in common get no mark. */
function markLines(h: Hunk): void {
  runs(h.lines, (del, add) => {
    if (del.length !== add.length) {
      return;
    }
    del.forEach((d, i) => {
      const a = add[i];
      const n = Math.min(d.text.length, a.text.length);
      let start = 0;
      while (start < n && d.text[start] === a.text[start]) {
        start++;
      }
      let end = 0;
      while (end < n - start && d.text.at(-1 - end) === a.text.at(-1 - end)) {
        end++;
      }
      // A mark does not start or end inside a word.
      const joins = (one: string | undefined, two: string | undefined) => inWord.test(one ?? "") && inWord.test(two ?? "");
      while (start > 0 && (joins(d.text[start - 1], d.text[start]) || joins(a.text[start - 1], a.text[start]))) {
        start--;
      }
      while (end > 0 && (joins(d.text.at(-end), d.text.at(-1 - end)) || joins(a.text.at(-end), a.text.at(-1 - end)))) {
        end--;
      }
      const common = d.text.slice(0, start).trim().length + end;
      if (common * 3 < Math.max(d.text.trim().length, a.text.trim().length)) {
        return;
      }
      if (d.text.length - end > start) {
        d.mark = [start, d.text.length - end];
      }
      if (a.text.length - end > start) {
        a.mark = [start, a.text.length - end];
      }
    });
  });
}

/** SplitRow is a line of the view with the two sides beside each other. */
export interface SplitRow {
  left: DiffLine | null;
  right: DiffLine | null;
}

/** splitRows puts the removed lines beside the added lines. */
export function splitRows(lines: readonly DiffLine[]): SplitRow[] {
  const rows: SplitRow[] = [];
  runs(
    lines,
    (del, add) => {
      for (let i = 0; i < Math.max(del.length, add.length); i++) {
        rows.push({ left: del[i] ?? null, right: add[i] ?? null });
      }
    },
    (l) => rows.push({ left: l, right: l }),
  );
  return rows;
}

const changesText = (n: number) => `${n} ${n === 1 ? "change" : "changes"}`;

/** applySummary returns the line that tells the result of an apply or a discard. */
export function applySummary(res: api.ReviewApplyResult, discard: boolean): string {
  const items = res.items ?? [];
  const made = items.filter((i) => i.action === ("mkdir" as api.ReviewApplyItemAction) && i.status === ("applied" as api.ReviewApplyItemStatus)).length;
  // A new folder is not a change for the user, unless there is nothing else.
  const done = Math.max(0, res.applied - made);
  const what = done === 0 && made > 0 ? `${made} ${made === 1 ? "folder" : "folders"}` : changesText(done);
  const parts = [`${discard ? "Discarded" : "Applied"} ${what}`];
  if (res.refused > 0) {
    parts.push(`${res.refused} refused`);
  }
  if (res.conflicts > 0) {
    parts.push(`${res.conflicts} in conflict`);
  }
  const skipped = items.filter((i) => i.status === ("skipped" as api.ReviewApplyItemStatus)).length;
  if (skipped > 0) {
    parts.push(`${skipped} skipped`);
  }
  return parts.join(", ") + ".";
}

/** problemItems returns the items of an apply that the daemon did not apply. */
export function problemItems(res: api.ReviewApplyResult): api.ReviewApplyItem[] {
  return (res.items ?? []).filter((i) => i.status !== ("applied" as api.ReviewApplyItemStatus) && i.status !== ("planned" as api.ReviewApplyItemStatus));
}
