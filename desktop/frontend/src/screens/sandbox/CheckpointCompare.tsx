// <CheckpointCompare> shows what changed between a checkpoint and the state
// of now, or another checkpoint. It has the tree and the lines of the Changes
// tab, with no boxes: a comparison changes nothing. Only the text files of
// the workspace have lines. For the disk, the daemon tells the paths and the
// sizes.
//
// The paths and the patch come from the sandbox: they show only as text.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Icon } from "../../components/Icon.tsx";
import { modalOpen } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { useCall } from "../../lib/call.ts";
import { formatBytes, formatTime, plural } from "../../lib/format.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { plainKey } from "../../lib/shortcuts.ts";
import { Limits } from "../../lib/text.ts";
import { ChangeList, openTo } from "./ChangeList.tsx";
import { changesOf, nameOf, newestFirst, Now, type Part, partLabels, partsWith, patchesOf } from "./checkpoints.ts";
import { storedView, storeView } from "./DiffTab.tsx";
import { Lines, type View } from "./FileDiff.tsx";
import { changeTree, closedAtStart, type DiffLine, filesOf, isFolder, kindOf, modeChange, moreOfLine, parsePatch, PatchPage } from "./review.ts";
import "./changes.css";
import "./checkpoints.css";

export interface CheckpointCompareProps {
  sandbox: api.Sandbox;
  checkpoints: readonly api.Checkpoint[];
  checkpoint: api.Checkpoint;
  onClose: () => void;
  onRestore: () => void;
  /** busy stops the restore while another action runs. */
  busy: boolean;
}

export function CheckpointCompare({ sandbox: sb, checkpoints, checkpoint: cp, onClose, onRestore, busy }: CheckpointCompareProps) {
  const [to, setTo] = useState(Now);
  const { data, error, loading, reload } = useCall(() => SandboxService.DiffCheckpoint(sb.id, cp.id, to, true), [sb.id, cp.id, to]);
  // The answer of the last comparison does not show under the name of another one.
  const diff = data && data.to === to ? data : null;
  const [chosen, setChosen] = useState<Part | null>(null);
  const parts = partsWith(diff);
  const count = (p: Part) => diff?.[p]?.changes?.length ?? 0;
  const part = chosen && parts.includes(chosen) ? chosen : (parts.find((p) => count(p) > 0) ?? parts[0] ?? null);
  const total = parts.reduce((n, p) => n + count(p), 0);
  // The daemon gives the oldest checkpoint first.
  const older = to !== Now && checkpoints.findIndex((c) => c.id === to) < checkpoints.findIndex((c) => c.id === cp.id);
  const patches = useMemo(() => patchesOf(diff?.patch), [diff]);

  return (
    <div className="cp-compare" data-testid="checkpoint-compare">
      <div className="tab-toolbar">
        <button type="button" className="btn small" onClick={onClose}>
          All checkpoints
        </button>
        <h2>
          {older ? "Changes back from" : "Changes after"} <Untrusted value={nameOf(cp)} max={64} />
        </h2>
        <span className="grow" />
        <label className="label" htmlFor="cp-to">
          Compare with
        </label>
        <select id="cp-to" className="input" value={to} onChange={(e) => setTo(e.target.value)} data-testid="compare-to">
          <option value={Now}>The state of now</option>
          {newestFirst(checkpoints)
            .filter((c) => c.id !== cp.id)
            .map((c) => (
              <option key={c.id} value={c.id}>
                {nameOf(c)} ({formatTime(c.created_at)})
              </option>
            ))}
        </select>
        <button type="button" className="btn small" onClick={reload} disabled={loading}>
          Refresh
        </button>
        <button type="button" className="btn small" onClick={onRestore} disabled={busy}>
          Restore…
        </button>
      </div>
      <ErrorNote error={loading ? null : error} title="Cannot compare the checkpoint" />
      {!diff ? (
        loading ? (
          <p className="muted" role="status">
            Comparing…{to === Now ? " For a sandbox that runs, Sandpit first copies a part of its disk." : ""}
          </p>
        ) : null
      ) : (
        <>
          {total === 0 ? (
            <div className="empty" data-testid="compare-empty">
              <p>
                <strong>No changes.</strong>
              </p>
              <p>The two states have the same files.</p>
            </div>
          ) : part ? (
            <PartView
              key={`${diff.to}:${part}`}
              sandbox={sb}
              checkpoint={cp}
              to={to}
              part={part}
              list={diff[part]}
              patches={patches}
              patchCut={!!diff.patch_truncated}
              head={
                <div className="segments" role="group" aria-label="Part of the sandbox">
                  {parts.map((p) => (
                    <button key={p} type="button" aria-pressed={p === part} onClick={() => setChosen(p)} data-testid={`compare-${p}`}>
                      {partLabels[p]} {count(p)}
                      {diff[p]?.truncated ? "+" : ""}
                    </button>
                  ))}
                </div>
              }
            />
          ) : null}
          {(diff.notes ?? []).slice(0, 20).map((n, i) => (
            <p className="hint muted" key={i} data-testid="compare-note">
              <Untrusted value={n} max={Limits.message} />
            </p>
          ))}
        </>
      )}
    </div>
  );
}

interface PartViewProps {
  sandbox: api.Sandbox;
  checkpoint: api.Checkpoint;
  to: string;
  part: Part;
  list: api.CheckpointChanges | null | undefined;
  patches: ReadonlyMap<string, string>;
  patchCut: boolean;
  head: React.ReactNode;
}

function PartView({ sandbox: sb, checkpoint: cp, to, part, list, patches, patchCut, head }: PartViewProps) {
  const tree = useMemo(() => changeTree(changesOf(list)), [list]);
  const files = useMemo(() => filesOf(tree), [tree]);
  const [closed, setClosed] = useState<ReadonlySet<string>>(() => closedAtStart(tree));
  const [current, setCurrent] = useState(files[0]?.path ?? "");
  const [view, setView] = useState<View>(storedView);
  const at = files.findIndex((c) => c.path === current);
  const change = files[at];
  const patch = part === "workspace" && change ? patches.get(change.path) : undefined;
  const show = (path: string) => {
    setCurrent(path);
    setClosed((c) => openTo(c, path));
  };
  const step = (by: number) => {
    const next = files[at + by];
    if (next) {
      show(next.path);
    }
  };
  // The keys j and k go to the next and the previous file, as in the
  // Changes tab.
  const stepNow = useRef(step);
  useEffect(() => {
    stepNow.current = step;
  });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const key = plainKey(e);
      if ((key === "j" || key === "k") && !modalOpen()) {
        e.preventDefault();
        stepNow.current(key === "j" ? 1 : -1);
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
  const choose = (v: View) => {
    setView(v);
    storeView(v);
  };
  const cmd = ["sandpit checkpoint diff", sb.name, cp.id, to === Now ? "" : to, "--patch"].filter(Boolean).join(" ");
  return (
    <div className="review">
      <section className="review-files" aria-label="Changed files of this part">
        <div className="review-bar">{head}</div>
        {files.length === 0 ? <p className="muted cp-none">No changes in this part.</p> : null}
        <ChangeList
          tree={tree}
          current={current}
          closed={closed}
          selected={none}
          viewed={none}
          disabled={false}
          onShow={show}
          onClosed={(path, c) => setClosed((s) => (c ? new Set(s).add(path) : new Set([...s].filter((p) => p !== path))))}
        />
        {list?.truncated ? <p className="muted cp-none">The daemon does not list all changes.</p> : null}
      </section>
      {change ? (
        <section className="review-file" aria-label="Change" data-testid="compare-file">
          <header className="review-head">
            <div className="review-title">
              <h2>
                <Untrusted value={part === "disk" ? `/${change.path}` : change.path} max={Limits.path} className="mono" testId="compare-path" />
              </h2>
              <span className={`badge ${kindOf(change).style}`}>{kindOf(change).label}</span>
              {change.binary || (change.lines_added == null && change.lines_deleted == null) ? null : (
                <span className="nowrap">
                  <span className="add-count">+{change.lines_added ?? 0}</span> <span className="del-count">-{change.lines_deleted ?? 0}</span>
                </span>
              )}
              {modeChange(change) ? <span className="muted nowrap">Permissions {modeChange(change)}</span> : null}
            </div>
            <div className="review-tools">
              <button type="button" className="btn small icon-btn" disabled={at <= 0} onClick={() => step(-1)} aria-label="Previous file" title="Previous file (k)" aria-keyshortcuts="k">
                <Icon name="up" />
              </button>
              <button type="button" className="btn small icon-btn" disabled={at >= files.length - 1} onClick={() => step(1)} aria-label="Next file" title="Next file (j)" aria-keyshortcuts="j">
                <Icon name="down" />
              </button>
              <span className="muted nowrap">
                {at + 1} of {files.length}
              </span>
              <span className="grow" />
              {patch ? (
                <div className="segments" role="group" aria-label="View">
                  <button type="button" aria-pressed={view === "unified"} onClick={() => choose("unified")}>
                    Unified
                  </button>
                  <button type="button" aria-pressed={view === "split"} onClick={() => choose("split")}>
                    Split
                  </button>
                </div>
              ) : null}
            </div>
          </header>
          <div className="review-lines" role="region" aria-label="Changed lines" tabIndex={0} key={change.path}>
            {patch && !change.binary ? (
              <FileLines patch={patch} path={change.path} view={view} />
            ) : (
              <About change={change} part={part} lost={part === "workspace" && patchCut} command={cmd} />
            )}
          </div>
        </section>
      ) : null}
    </div>
  );
}

const none: ReadonlySet<string> = new Set();

function FileLines({ patch, path, view }: { patch: string; path: string; view: View }) {
  const [limit, setLimit] = useState(PatchPage);
  const [lengths, setLengths] = useState<ReadonlyMap<number, number>>(new Map());
  const parsed = useMemo(() => parsePatch(patch, limit, lengths), [patch, limit, lengths]);
  const onRest = useCallback((l: DiffLine) => setLengths((m) => new Map(m).set(l.at, moreOfLine(l))), []);
  if (!parsed.files.some((f) => f.hunks.length > 0)) {
    return (
      <div className="file-diff">
        <p>The content does not change. Only the permissions change, or the file is empty.</p>
      </div>
    );
  }
  return (
    <div className="file-diff">
      <Lines files={parsed.files} path={path} view={view} onRest={onRest} before="the checkpoint" />
      {parsed.more > 0 ? (
        <div className="row">
          <button type="button" className="btn small" onClick={() => setLimit((n) => n + PatchPage)}>
            Show more lines
          </button>
          <span className="muted">{plural(parsed.more, "line", "lines")} not shown.</span>
        </div>
      ) : null}
    </div>
  );
}

/** About takes the place of the lines for a change with no lines. */
function About({ change: c, part, lost, command }: { change: api.ReviewChange; part: Part; lost: boolean; command: string }) {
  const size = (s: api.ReviewSide | null | undefined) => (typeof s?.size === "number" ? formatBytes(s.size) : s ? "Not known" : "No file");
  let text: string;
  if (isFolder(c)) {
    text = !c.old ? "This folder is new." : !c.new ? "This folder is not there any more." : "Only the permissions of the folder change.";
  } else if (c.binary) {
    text = "This is a binary file. It has no lines to show.";
  } else if (part === "disk") {
    text = "This file is on the disk of the sandbox. Sandpit compares its content, but it does not show the lines.";
  } else if (part === "review") {
    text = "This file waits for a review. To see its lines, open the Changes tab.";
  } else {
    text = lost ? "The patch is too large to show the lines of this file." : "Sandpit has no lines for this file.";
  }
  return (
    <div className="file-diff">
      <div className="file-panel" data-testid="compare-about">
        <p>{text}</p>
        {lost && !isFolder(c) && !c.binary ? (
          <p>
            To write the patch in a terminal, run: <code>{command}</code>
          </p>
        ) : null}
        {isFolder(c) ? null : (
          <dl className="details">
            <dt>Size before</dt>
            <dd>{size(c.old)}</dd>
            <dt>Size after</dt>
            <dd>{size(c.new)}</dd>
          </dl>
        )}
      </div>
    </div>
  );
}
