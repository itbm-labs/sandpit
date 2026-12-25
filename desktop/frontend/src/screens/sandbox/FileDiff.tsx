// <FileDiff> shows one change of the Changes tab: what changed, the notes of
// the daemon, and the lines of the patch. The patch is for the digests that
// the list showed: the daemon reads the sandbox again, and refuses the
// patch of another content. So an apply writes what this part shows.
//
// The lines come from the guest. They show as text nodes, with colours from
// lib/highlight.ts.

import { type CSSProperties, memo, type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { formatBytes, plural } from "../../lib/format.ts";
import { highlight, langOf, type Token } from "../../lib/highlight.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { changesAt, type DiffLine, expectFor, type FilePatch, type Hunk, isFolder, moreOfLine, parsePatch, PatchPage, splitRows, versionOf } from "./review.ts";

/** View is how the tab shows the lines: one column, or the host beside the sandbox. */
export type View = "unified" | "split";

/** Patches keeps the last patches, so that a file that the user viewed shows at once. */
export class Patches {
  static readonly max = 30;
  private readonly m = new Map<string, { text: string; truncated: boolean }>();
  get(version: string) {
    return this.m.get(version);
  }
  set(version: string, p: { text: string; truncated: boolean }): void {
    this.m.delete(version);
    this.m.set(version, p);
    for (const k of this.m.keys()) {
      if (this.m.size <= Patches.max) {
        return;
      }
      this.m.delete(k);
    }
  }
}

export interface FileDiffProps {
  sandboxID: string;
  change: api.ReviewChange;
  changes: readonly api.ReviewChange[];
  patches: Patches;
  view: View;
  onReload: () => void;
  /**
   * onPatch gives the text of the patch when it is there, for a copy. whole
   * tells that the tab shows each character of it.
   */
  onPatch: (p: { version: string; text: string; whole: boolean }) => void;
}

/** hasPatch tells if the daemon has lines for a change. */
function hasPatch(c: api.ReviewChange): boolean {
  return !isFolder(c) && !c.binary;
}

function modeText(mode: number | null | undefined): string {
  return typeof mode === "number" && Number.isInteger(mode) && mode >= 0 ? (mode & 0o7777).toString(8).padStart(4, "0") : "";
}

function sideText(s: api.ReviewSide | null | undefined): string {
  switch (s?.type as string | undefined) {
    case undefined:
      return "nothing";
    case "dir":
      return "a folder";
    case "symlink":
      return "a symbolic link";
    case "file":
      return typeof s?.size === "number" ? `a file of ${formatBytes(s.size)}` : "a file";
    default:
      return "another type of file";
  }
}

/** facts are the lines over the patch that tell what the patch does not show. */
function facts(c: api.ReviewChange): string[] {
  const out: string[] = [];
  const a = modeText(c.old?.mode);
  const b = modeText(c.new?.mode);
  if (c.old && c.new && c.old.type !== c.new.type) {
    out.push(`The host has ${sideText(c.old)}. The sandbox has ${sideText(c.new)}.`);
  }
  if (a && b && a !== b) {
    out.push(`The permissions change from ${a} to ${b}.`);
  }
  return out;
}

export function FileDiff({ sandboxID, change, changes, patches, view, onReload, onPatch }: FileDiffProps) {
  const version = versionOf(change);
  const [patch, setPatch] = useState(() => patches.get(version) ?? null);
  const [error, setError] = useState<AppError | null>(null);
  const [limit, setLimit] = useState(PatchPage);
  // lengths has the lines of which the user wants to see more.
  const [lengths, setLengths] = useState<ReadonlyMap<number, number>>(new Map());
  const now = useRef({ changes, onPatch });
  useEffect(() => {
    now.current = { changes, onPatch };
  });
  const wanted = hasPatch(change);
  const path = change.path;

  useEffect(() => {
    if (!wanted || patches.get(version)) {
      return;
    }
    let live = true;
    void attempt(SandboxService.PatchSeen(sandboxID, [path], expectFor(now.current.changes, [path]), -1)).then((r) => {
      if (r.error) {
        if (live) {
          setError(r.error);
        }
        return;
      }
      const p = { text: r.value?.text ?? "", truncated: !!r.value?.truncated };
      patches.set(version, p);
      if (live) {
        setPatch(p);
      }
    });
    return () => {
      live = false;
    };
  }, [sandboxID, path, version, wanted, patches]);

  const parsed = useMemo(() => parsePatch(patch?.text ?? "", limit, lengths), [patch, limit, lengths]);
  const whole = !!patch && !patch.truncated && parsed.more === 0 && parsed.cut === 0;
  const onRest = useCallback((l: DiffLine) => setLengths((m) => new Map(m).set(l.at, moreOfLine(l))), []);
  useEffect(() => {
    if (patch) {
      now.current.onPatch({ version, text: patch.text, whole });
    }
  }, [patch, version, whole]);

  const lines = parsed.files.some((f) => f.hunks.length > 0);
  return (
    <div className="file-diff">
      {facts(change).map((f) => (
        <p key={f} className="file-fact">
          {f}
        </p>
      ))}
      {error ? (
        <>
          <ErrorNote error={error} title="Cannot load the lines of this change" />
          {error.code === Codes.conflict ? (
            <div>
              <button type="button" className="btn" onClick={onReload}>
                Load the changes again
              </button>
            </div>
          ) : null}
        </>
      ) : !wanted ? (
        <Panel change={change} />
      ) : !patch ? (
        <p className="muted" role="status">
          Loading the lines…
        </p>
      ) : lines ? (
        <Lines files={parsed.files} path={path} view={view} onRest={onRest} />
      ) : (
        <Panel change={change} binary={parsed.files.some((f) => f.binary)} />
      )}
      {!error && parsed.more > 0 ? (
        <div className="row">
          <button type="button" className="btn small" onClick={() => setLimit((n) => n + PatchPage)} data-testid="patch-more">
            Show more lines
          </button>
          <span className="muted">{plural(parsed.more, "line", "lines")} not shown.</span>
        </div>
      ) : null}
      {!error && parsed.cut > 0 ? (
        <p className="muted" data-testid="patch-cut-lines">
          {parsed.cut === 1 ? "The end of 1 long line is" : `The ends of ${parsed.cut} long lines are`} not shown. To see it, select the button at the end of the line.
        </p>
      ) : null}
      {patch?.truncated && parsed.more === 0 ? (
        <p className="muted" data-testid="patch-cut">
          The patch is too large to show in full. To see all of it, run <code>sandpit diff</code> with the name of the sandbox in a terminal on
          the host.
        </p>
      ) : null}
      {change.kind === ("type_changed" as api.ReviewChangeKind) && changesAt(changes, [path]).length > 1 ? (
        <p className="muted">The files in the new folder are changes of their own.</p>
      ) : null}
    </div>
  );
}

/** Panel takes the place of the lines for a change with no lines. */
function Panel({ change, binary }: { change: api.ReviewChange; binary?: boolean }) {
  const { old: a, new: b } = change;
  let text: ReactNode;
  if (isFolder(change)) {
    text = !a ? "The sandbox made this folder." : !b ? "The sandbox removed this folder." : "The folder has the same files. Only its permissions change.";
  } else if (change.binary || binary) {
    const large = (change.notes ?? []).includes("large");
    text = large ? "This file is too large to show its lines." : "This is a binary file. It has no lines to show.";
  } else {
    text = "The content does not change.";
  }
  const size = (s: api.ReviewSide | null | undefined) => (typeof s?.size === "number" && !isFolder(change) ? formatBytes(s.size) : "");
  return (
    <div className="file-panel" data-testid="patch-panel">
      <p>{text}</p>
      {size(a) || size(b) ? (
        <dl className="details">
          <dt>Size on the host</dt>
          <dd>{size(a) || "No file"}</dd>
          <dt>Size in the sandbox</dt>
          <dd>{size(b) || "No file"}</dd>
        </dl>
      ) : null}
      {b?.link ? (
        <p>
          The link goes to <Untrusted value={b.link} max={Limits.path} className="mono" />.
        </p>
      ) : null}
    </div>
  );
}

interface Piece {
  kind: string;
  text: string;
  mark: boolean;
}

/** pieces cuts the tokens of a line at the ends of its mark. */
function pieces(tokens: readonly Token[], mark: DiffLine["mark"]): Piece[] {
  const out: Piece[] = [];
  let at = 0;
  for (const t of tokens) {
    const end = at + t.text.length;
    const cuts = [at, ...(mark ?? []).filter((n) => n > at && n < end), end];
    for (let i = 0; i + 1 < cuts.length; i++) {
      out.push({ kind: t.kind, text: t.text.slice(cuts[i] - at, cuts[i + 1] - at), mark: !!mark && cuts[i] >= mark[0] && cuts[i + 1] <= mark[1] });
    }
    at = end;
  }
  return out;
}

interface CodeProps {
  line: DiffLine;
  tokens: readonly Token[];
  showCR: boolean;
  onRest: (l: DiffLine) => void;
}

const Code = memo(function Code({ line, tokens, showCR, onRest }: CodeProps) {
  return (
    <>
      {pieces(tokens, line.mark).map((p, i) =>
        p.kind === "text" && !p.mark ? (
          p.text
        ) : (
          <span key={i} className={`tk ${p.kind}${p.mark ? " mark" : ""}`}>
            {p.text}
          </span>
        ),
      )}
      {line.rest > 0 ? (
        <button type="button" className="line-rest" onClick={() => onRest(line)} data-testid="line-rest">
          Show more: {plural(line.rest, "character", "characters")} not shown
        </button>
      ) : null}
      {showCR && line.cr ? (
        <span className="line-end" title="The line ends with a carriage return (CR)">
          CR
        </span>
      ) : null}
      {line.noEnd ? <span className="line-end">No line feed at the end</span> : null}
    </>
  );
});

const signs = { same: " ", add: "+", del: "-" } as const;

function hunkText(h: Hunk, before: string): string {
  const last = h.lines.findLast((l) => l.new !== undefined)?.new;
  return last === undefined ? `From line ${h.old} of ${before}` : last === h.new ? `Line ${h.new}` : `Lines ${h.new} to ${last}`;
}

export interface LinesProps {
  files: readonly FilePatch[];
  path: string;
  view: View;
  onRest: (l: DiffLine) => void;
  /** before names the side of the removed lines. */
  before?: string;
}

/** Lines shows the lines of patches with the colours of the file at path. */
export const Lines = memo(function Lines({ files, path, view, onRest, before = "the host" }: LinesProps) {
  const lang = useMemo(() => langOf(path), [path]);
  // The two sides are two texts: a comment that starts on one side does
  // not change the colours of the other one.
  const tokens = useMemo(() => {
    const m = new Map<DiffLine, Token[]>();
    for (const f of files) {
      for (const h of f.hunks) {
        for (const side of ["del", "add"] as const) {
          const lines = h.lines.filter((l) => l.kind === "same" || l.kind === side);
          highlight(
            lines.map((l) => l.text),
            lang,
          ).forEach((t, i) => m.set(lines[i], t));
        }
      }
    }
    return m;
  }, [files, lang]);
  const all = files.flatMap((f) => f.hunks.flatMap((h) => h.lines));
  const showCR = all.some((l) => l.cr) && all.some((l) => !l.cr);
  const digits = String(all.reduce((n, l) => Math.max(n, l.old ?? 0, l.new ?? 0), 0)).length;
  const code = (l: DiffLine) => <Code line={l} tokens={tokens.get(l) ?? []} showCR={showCR} onRest={onRest} />;
  const cell = (l: DiffLine | null, n: number | undefined) => (
    <div className={`dc ${l?.kind ?? "none"}`}>
      <span className="dn" data-n={n} />
      <span className="ds">{l ? signs[l.kind] : ""}</span>
      <span className="dt">{l ? code(l) : null}</span>
    </div>
  );
  return (
    <div className={`diff ${view}`} data-testid="patch" data-view={view} style={{ "--digits": digits } as CSSProperties}>
      {files.map((f, i) => (
        <div key={i}>
          {files.length > 1 && f.title ? (
            <div className="dh">
              <Untrusted value={f.title} max={Limits.path} />
            </div>
          ) : null}
          {f.hunks.map((h, j) => (
            <div className="hunk" key={j}>
              {j > 0 || h.old > 1 || h.new > 1 ? <div className="dh">{hunkText(h, before)}</div> : null}
              {view === "split"
                ? splitRows(h.lines).map((r, k) => (
                    <div className="dl" key={k}>
                      {cell(r.left, r.left?.old)}
                      {cell(r.right, r.right?.new)}
                    </div>
                  ))
                : h.lines.map((l, k) => (
                    <div className={`dl ${l.kind}`} key={k} data-testid="diff-line">
                      <span className="dn" data-n={l.old} />
                      <span className="dn" data-n={l.new} />
                      <span className="ds">{signs[l.kind]}</span>
                      <span className="dt">{code(l)}</span>
                    </div>
                  ))}
            </div>
          ))}
        </div>
      ))}
    </div>
  );
});
