// Rules of the Changes tab that do not need React: the tree of the
// changes, the selection, the marks of the files that the user viewed, and
// the lines of a patch. The paths and the patches come from a guest. The
// functions here give text only, and never make HTML of it.

import { plural } from "../../lib/format.ts";
import type { api } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";

/** PatchPage is the number of lines of a patch that the tab shows first, and adds with each "Show more lines". */
export const PatchPage = 2000;

/** MaxPatchLine is the most characters of one patch line that the tab shows first. The line then has a button that shows more of it (moreOfLine). */
export const MaxPatchLine = 2000;

// PageChars is the most characters of a patch that come with PatchPage
// lines. A file of long lines, for example a minified script, shows fewer
// lines at a time, so that the page does not stop.
const PageChars = 400_000;

/** isFolder tells if a change is only a folder: the host and the sandbox have a folder or nothing at the path. */
export function isFolder(c: api.ReviewChange): boolean {
  const dir = "dir" as api.ReviewSideType;
  return (!!c.old || !!c.new) && (!c.old || c.old.type === dir) && (!c.new || c.new.type === dir);
}

function modeText(mode: number | null | undefined): string {
  return typeof mode === "number" && Number.isInteger(mode) && mode >= 0 ? (mode & 0o7777).toString(8).padStart(4, "0") : "";
}

/** modeChange tells how the permissions of a file change, for example "from 0644 to 0755", or "". */
export function modeChange(c: api.ReviewChange): string {
  const a = modeText(c.old?.mode);
  const b = modeText(c.new?.mode);
  return a && b && a !== b ? `from ${a} to ${b}` : "";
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

/**
 * counted returns the changes that count for the user: all but the folders
 * that only hold other changes. A new folder with nothing in it counts. The
 * number of filesOf and the number of the daemon (ReviewInfo.files) follow
 * the same rule.
 */
export function counted(changes: readonly api.ReviewChange[]): api.ReviewChange[] {
  const folders = new Set(changes.filter(isFolder).map((c) => c.path));
  const holds = new Set<string>();
  if (folders.size > 0) {
    for (const c of changes) {
      for (let i = c.path.lastIndexOf("/"); i > 0; i = c.path.lastIndexOf("/", i - 1)) {
        const over = c.path.slice(0, i);
        if (folders.has(over)) {
          // The folders over this one hold it.
          holds.add(over);
          break;
        }
      }
    }
  }
  return changes.filter((c) => !holds.has(c.path));
}

/** countText returns "2 changes", or "1 folder" when there are only folders. */
export function countText(changes: readonly api.ReviewChange[]): string {
  const list = counted(changes);
  return list.length > 0 && list.every(isFolder) ? plural(list.length, "folder", "folders") : plural(list.length, "change", "changes");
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
export function applyRequest(changes: readonly api.ReviewChange[], paths: readonly string[], opts: { discard?: boolean; overwrite?: boolean; merge?: boolean } = {}): api.ReviewApply {
  const req: api.ReviewApply = { paths: [...paths], expect: expectFor(changes, paths) };
  if (opts.discard) {
    req.discard = true;
  }
  if (opts.overwrite) {
    req.overwrite = true;
  }
  if (opts.merge) {
    req.merge = true;
  }
  return req;
}

/** maxHiddenPaths is the largest number of ignored paths in a note. */
const maxHiddenPaths = 3;

/**
 * hiddenNotes returns the notes about the changes that are not in the list:
 * the Git data of the sandbox, and the changes in paths that .gitignore
 * ignores. The paths come from the guest, so the notes have cleaned text.
 */
export function hiddenNotes(diff: api.ReviewDiff | null | undefined): string[] {
  const out: string[] = [];
  const git = diff?.git;
  if (git) {
    const has: string[] = [];
    if (git.commits > 0) {
      has.push(`${git.commits_unknown ? "at least " : ""}${plural(git.commits, "commit", "commits")}`);
    } else if (git.commits_unknown) {
      has.push("new Git data");
    }
    if (git.stash) {
      has.push("a Git stash");
    }
    if (has.length > 0) {
      out.push(`The sandbox has ${has.join(" and ")} in its private .git folder. Sandpit never copies Git data to the host.`);
    }
  }
  const ignored = diff?.ignored;
  if (ignored && ignored.changes > 0) {
    const all = ignored.paths ?? [];
    const paths = all.slice(0, maxHiddenPaths).map((p) => cleanText(p.path, 80));
    const more = all.length - paths.length + ignored.more_paths;
    out.push(
      `${plural(ignored.changes, "change", "changes")} in ignored paths (${paths.join(", ")}${more > 0 ? ` and ${more} more` : ""}) ` +
        `${ignored.changes === 1 ? "is" : "are"} not in the list. To see them, run sandpit diff with --ignored in a terminal on the host.`,
    );
  }
  return out;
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

/** Caution is a change that the user must look at before an apply. */
export interface Caution {
  change: api.ReviewChange;
  /** reasons are sentences. */
  reasons: string[];
}

/**
 * cautions returns the changes that the question of an apply names, with the
 * reasons: the files that a program on the host can run come first. partial
 * is the path of a file of which the tab did not show all lines, or "".
 */
export function cautions(changes: readonly api.ReviewChange[], partial = ""): Caution[] {
  const out: { rank: number; caution: Caution }[] = [];
  for (const change of changes) {
    const notes = change.notes ?? [];
    const reasons: string[] = [];
    if (notes.includes("host-code")) {
      reasons.push("Programs on your computer can run it.");
    }
    if (notes.includes("executable")) {
      reasons.push("The change makes it a program.");
    }
    if (notes.includes("large")) {
      reasons.push("It is too large to show.");
    } else if (change.binary) {
      reasons.push("It is a binary file, so the app does not show its content.");
    } else if (partial !== "" && change.path === partial) {
      reasons.push("The app did not show all of its lines.");
    }
    if (reasons.length > 0) {
      out.push({ rank: notes.includes("host-code") ? 0 : notes.includes("executable") ? 1 : 2, caution: { change, reasons } });
    }
  }
  return out.sort((a, b) => a.rank - b.rank).map((c) => c.caution);
}

/** isMoved tells if the changes that some paths select are not the same any more as the changes of a question. */
export function isMoved(asked: readonly api.ReviewChange[], changes: readonly api.ReviewChange[], paths: readonly string[]): boolean {
  const now = changesAt(changes, paths);
  const versions = new Set(asked.map(versionOf));
  return now.length !== asked.length || now.some((c) => !versions.has(versionOf(c)));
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
  "host-edited": "Host edited it too",
};

const noteHelp: Record<string, string> = {
  mode: "The change sets other permissions.",
  executable: "The change makes the file a program.",
  "setuid-dropped": "Sandpit does not copy the set-user-ID or the set-group-ID bit.",
  "host-code": "Programs on your computer can run this file, for example a build tool or an editor. Read it before you apply it.",
  large: "The file is too large to show.",
  "host-edited": "The file on your computer changed while the sandbox ran, before the sandbox wrote it. That change can be missing in the file of the sandbox.",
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
  /** at is the place of the line in the patch. */
  at: number;
  /** old and new are the line numbers on the host and in the sandbox. */
  old?: number;
  new?: number;
  text: string;
  /** rest is the number of the characters after text that the tab does not show. */
  rest: number;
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

/**
 * clipped cleans one line and cuts it after max characters. Control and
 * bidi characters become U+FFFD, and tabs stay. rest is the number of the
 * characters after the cut.
 */
function clipped(s: string, max = MaxPatchLine): { text: string; rest: number } {
  let end = Math.min(s.length, max);
  const last = s.charCodeAt(end - 1);
  if (end < s.length && last >= 0xd800 && last < 0xdc00) {
    // The two parts of a character stay together.
    end--;
  }
  return { text: cleanText(s.slice(0, end), { max: Math.max(1, end), multiline: true }), rest: s.length - end };
}

/**
 * moreOfLine returns the most characters of a line after the user selects
 * its button. Each step shows more than the last one, because one line of
 * a guest can have all characters of a large file.
 */
export function moreOfLine(l: Pick<DiffLine, "text">): number {
  return Math.max(50_000, 2 * l.text.length);
}

/** Patch is what the tab shows of a patch. */
export interface Patch {
  files: FilePatch[];
  /** more is the number of the lines that the tab does not show. */
  more: number;
  /** cut is the number of the lines that the tab shows only in part. */
  cut: number;
}

/**
 * parsePatch reads the patch of the daemon (internal/review/patch.go). At
 * most maxLines lines of the files come back, and fewer when the lines are
 * long. lengths has the most characters of the lines of which the user
 * wants to see more, by DiffLine.at.
 */
export function parsePatch(text: string, maxLines = PatchPage, lengths: ReadonlyMap<number, number> = new Map()): Patch {
  const maxChars = (maxLines / PatchPage) * PageChars;
  let chars = 0;
  let cut = 0;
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
  for (const [at, line] of raw.entries()) {
    const h = /^@@ -(\d{1,9})(?:,\d{1,9})? \+(\d{1,9})(?:,\d{1,9})? @@/.exec(line);
    if (h) {
      const f: FilePatch = file ?? start("");
      oldLine = Number(h[1]);
      newLine = Number(h[2]);
      hunk = { old: oldLine, new: newLine, lines: [] };
      if (more === 0 && shown < maxLines && chars < maxChars) {
        f.hunks.push(hunk);
      }
      continue;
    }
    if (line.startsWith("diff --git ")) {
      start(clipped(line.slice(11)).text);
      continue;
    }
    const sign = line[0];
    if (hunk && (sign === " " || sign === "+" || sign === "-" || line === "")) {
      const kind = sign === "+" ? "add" : sign === "-" ? "del" : "same";
      const n = { old: kind === "add" ? undefined : oldLine++, new: kind === "del" ? undefined : newLine++ };
      if (shown >= maxLines || chars >= maxChars) {
        more++;
        continue;
      }
      shown++;
      chars += Math.min(line.length, MaxPatchLine);
      const cr = line.endsWith("\r");
      const part = clipped(line.slice(1, cr ? -1 : undefined), lengths.get(at));
      if (part.rest > 0) {
        cut++;
      }
      hunk.lines.push({ kind, at, ...n, ...part, cr });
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
    } else if (line.startsWith("Binary files ") || line === "GIT binary patch") {
      f.binary = true;
    }
  }
  for (const f of files) {
    f.hunks.forEach(markLines);
  }
  return { files, more, cut };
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

/**
 * applySummary returns the line that tells the result of an apply or a
 * discard. all are the changes of the tab at the request: the summary counts
 * them in the same way as the question (countText).
 */
export function applySummary(res: api.ReviewApplyResult, discard: boolean, all: readonly api.ReviewChange[]): string {
  const items = res.items ?? [];
  const byPath = new Map(all.map((c) => [c.path, c]));
  const done = items.filter((i) => i.status === ("applied" as api.ReviewApplyItemStatus));
  const known = done.flatMap((i) => byPath.get(i.path) ?? []);
  // The daemon can apply a change that the tab did not have, for example a
  // new folder over a file.
  const other = done.filter((i) => !byPath.has(i.path) && i.action !== ("mkdir" as api.ReviewApplyItemAction)).length;
  const what = items.length === 0 ? plural(res.applied, "change", "changes") : other > 0 ? plural(counted(known).length + other, "change", "changes") : countText(known);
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
