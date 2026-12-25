// <PatchView> shows a patch of a task: one part for each file. The lines
// come from the guest, and show as text with the colours of the Changes tab
// (sandbox/FileDiff.tsx).

import { useCallback, useMemo, useState } from "react";
import { Untrusted } from "../../components/Untrusted.tsx";
import { plural } from "../../lib/format.ts";
import type { PatchText } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { Lines, type View } from "../sandbox/FileDiff.tsx";
import { type DiffLine, type FilePatch, moreOfLine, parsePatch, PatchPage } from "../sandbox/review.ts";
import { patchPath } from "./model.ts";
import "../sandbox/changes.css";

/** FilePage is the number of files that the page shows at first. A patch of a guest can have very many files with no lines. */
export const FilePage = 300;

export interface PatchViewProps {
  patch: PatchText;
  view: View;
  /** empty is the text for a patch with no files. */
  empty: string;
  /** command shows the whole patch in a terminal. */
  command: string;
}

export function PatchView({ patch, view, empty, command }: PatchViewProps) {
  const [limit, setLimit] = useState(PatchPage);
  const [most, setMost] = useState(FilePage);
  const [lengths, setLengths] = useState<ReadonlyMap<number, number>>(new Map());
  const parsed = useMemo(() => parsePatch(patch.text, limit, lengths), [patch, limit, lengths]);
  const onRest = useCallback((l: DiffLine) => setLengths((m) => new Map(m).set(l.at, moreOfLine(l))), []);
  if (parsed.files.length === 0) {
    return (
      <p className="muted" data-testid="patch-empty">
        {empty}
      </p>
    );
  }
  return (
    <div className="task-patch" data-testid="task-patch">
      {parsed.files.slice(0, most).map((f, i) => (
        <FilePart key={i} file={f} view={view} onRest={onRest} cut={parsed.more > 0} />
      ))}
      {parsed.files.length > most ? (
        <div className="row">
          <button type="button" className="btn small" onClick={() => setMost((n) => n + FilePage)} data-testid="patch-more-files">
            Show more files
          </button>
          <span className="muted">{plural(parsed.files.length - most, "file", "files")} not shown.</span>
        </div>
      ) : null}
      {parsed.more > 0 ? (
        <div className="row">
          <button type="button" className="btn small" onClick={() => setLimit((n) => n + PatchPage)} data-testid="patch-more">
            Show more lines
          </button>
          <span className="muted">{plural(parsed.more, "line", "lines")} not shown.</span>
        </div>
      ) : null}
      {patch.truncated && parsed.more === 0 ? (
        <p className="muted">
          The patch is too large to show in full. To see all of it, run <code>{command}</code> in a terminal.
        </p>
      ) : null}
    </div>
  );
}

/** aboutFile tells about a file with no lines. */
function aboutFile(f: FilePatch, cut: boolean): string {
  if (f.binary) {
    return "This is a binary file. It has no lines to show.";
  }
  if (cut) {
    return "To see the lines of this file, select Show more lines.";
  }
  if (f.oldMode && f.newMode) {
    return `The permissions change from ${f.oldMode} to ${f.newMode}.`;
  }
  return f.newMode ? "The new file is empty." : f.oldMode ? "The deleted file was empty." : "The content does not change.";
}

function FilePart({ file, view, onRest, cut }: { file: FilePatch; view: View; onRest: (l: DiffLine) => void; cut: boolean }) {
  const path = patchPath(file.title);
  const files = useMemo(() => [file], [file]);
  const lines = file.hunks.flatMap((h) => h.lines);
  const count = (kind: DiffLine["kind"]) => lines.filter((l) => l.kind === kind).length;
  const kind = file.newMode && !file.oldMode ? "new" : file.oldMode && !file.newMode ? "deleted" : "";
  return (
    <details className="fold task-file" open data-testid="task-file">
      <summary>
        <Untrusted value={path} max={Limits.path} className="mono wrap-any" />
        {kind ? <span className={`badge ${kind === "new" ? "ok" : "bad"}`}>{kind === "new" ? "Added" : "Deleted"}</span> : null}
        {lines.length > 0 && !cut ? (
          <span className="task-file-count">
            <span className="add-count">+{count("add")}</span> <span className="del-count">-{count("del")}</span>
          </span>
        ) : null}
      </summary>
      {lines.length > 0 ? <Lines files={files} path={path} view={view} onRest={onRest} /> : <p className="muted task-file-note">{aboutFile(file, cut)}</p>}
    </details>
  );
}
