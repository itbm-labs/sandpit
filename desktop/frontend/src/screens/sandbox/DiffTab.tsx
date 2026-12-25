// The Changes tab of a sandbox in review mode: the changes that the
// sandbox made and that the host workspace does not have yet. The tree on
// the left has all changes, and the right side shows one of them. The user
// applies changes to the workspace or discards them: one file, or all that
// have a mark in their box. Each request sends the digests that the tab
// showed (expect), so the daemon refuses a change that is not the same any
// more.
//
// The paths and the patches come from the guest: the tab shows them only as
// text (review.ts, ChangeList.tsx, FileDiff.tsx). The tab never opens a path.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Icon } from "../../components/Icon.tsx";
import { Menu } from "../../components/Menu.tsx";
import { modalOpen } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { copyText } from "../../lib/copy.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { plainKey } from "../../lib/shortcuts.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { ChangeList, openTo } from "./ChangeList.tsx";
import { UndoApplyDialog } from "./CheckpointDialogs.tsx";
import { FileDiff, Patches, type View } from "./FileDiff.tsx";
import { isOfSandbox } from "./model.ts";
import {
  applyRequest,
  applySummary,
  cautions,
  changesAt,
  changeTree,
  type ChangeTree,
  closedAtStart,
  countText,
  filesOf,
  hiddenNotes,
  isFolder,
  isMoved,
  kindOf,
  needsQuestion,
  noteOf,
  problemItems,
  removedOver,
  requestPaths,
  toggled,
  versionOf,
} from "./review.ts";
import "./changes.css";

export interface DiffTabProps {
  sandbox: api.Sandbox;
  /** onUnsupported tells that the daemon has no review API. */
  onUnsupported: () => void;
}

interface Result {
  discard: boolean;
  res: api.ReviewApplyResult;
  /** changes are the changes of the request. */
  changes: api.ReviewChange[];
}

/**
 * Question is one request to apply or to discard. The list can load again
 * while the question is open, so the question keeps the changes that the
 * user saw: the request sends the digests of these.
 */
interface Question {
  discard: boolean;
  /** paths are the paths of the request. */
  paths: string[];
  /** changes are all changes that the request selects. */
  changes: api.ReviewChange[];
  /** partial is the path of the file of which the tab did not show all lines, or "". */
  partial: string;
}

/** MaxCautions is the most files that the question of an apply names. */
const MaxCautions = 10;

/** ViewKey is the key of the choice of the view in the local storage. */
const ViewKey = "sandpit.diffView";

/** storedView returns the view of the lines that the user selected last. */
export function storedView(): View {
  try {
    return localStorage.getItem(ViewKey) === "split" ? "split" : "unified";
  } catch {
    return "unified";
  }
}

/** storeView keeps the view of the lines for the next time. */
export function storeView(v: View): void {
  try {
    localStorage.setItem(ViewKey, v);
  } catch {
    // The choice then holds until the tab closes.
  }
}

// The files that the user viewed, by sandbox ID. The marks stay while the
// app runs, also when the user opens another screen.
const viewedOf = new Map<string, ReadonlySet<string>>();

const emptyTree: ChangeTree = { roots: [], leaves: [] };

export function DiffTab({ sandbox, onUnsupported }: DiffTabProps) {
  const [diff, setDiff] = useState<api.ReviewDiff | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [loading, setLoading] = useState(false);
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [closed, setClosed] = useState<ReadonlySet<string>>(new Set());
  const [current, setCurrent] = useState("");
  const [viewed, setViewed] = useState<ReadonlySet<string>>(() => viewedOf.get(sandbox.id) ?? new Set());
  const [view, setView] = useState<View>(storedView);
  const [asking, setAsking] = useState<Question | null>(null);
  const [overwrite, setOverwrite] = useState(false);
  const [merge, setMerge] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<Result | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  // undoing is the checkpoint of the question to undo an apply, and undone
  // has the warnings of an undo that ended.
  const [undoing, setUndoing] = useState("");
  const [undone, setUndone] = useState<string[] | null>(null);
  const [patch, setPatch] = useState<{ version: string; text: string; whole: boolean } | null>(null);
  const [patches] = useState(() => new Patches());
  // listed is the number of changes that the daemon told at the last load.
  const [listed, setListed] = useState<number | undefined>(undefined);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const sandboxID = sandbox.id;
  const pending = sandbox.review?.pending;
  const pendingNow = useRef(pending);
  // The screen can give a new onUnsupported at each render. The ref keeps
  // load the same, so that the tab does not load the changes again.
  const unsupported = useRef(onUnsupported);
  useEffect(() => {
    unsupported.current = onUnsupported;
    pendingNow.current = pending;
  });

  const tree = useMemo(() => (diff ? changeTree(diff.changes ?? []) : emptyTree), [diff]);
  const files = useMemo(() => filesOf(tree), [tree]);
  const changes = useMemo(() => diff?.changes ?? [], [diff]);
  const change = files.find((c) => c.path === current) ?? null;
  const at = change ? files.indexOf(change) : -1;

  // place is the index of the file that shows. When an apply takes this
  // file away, the next file takes its place.
  const place = useRef(0);
  const first = useRef(true);
  // newest is the last load. load ends when the newest list is there, also
  // when an event starts another load before the first one has its answer.
  const newest = useRef<Promise<void> | null>(null);
  const loadOnce = useCallback(async (isNewest: () => boolean): Promise<void> => {
    setLoading(true);
    const r = await attempt(SandboxService.Diff(sandboxID, null, true));
    if (!isNewest()) {
      return newest.current ?? undefined;
    }
    setLoading(false);
    if (r.error) {
      if (r.error.code === Codes.notImplemented) {
        unsupported.current();
        return;
      }
      setError(r.error);
      return;
    }
    const d = r.value ?? null;
    setDiff(d);
    setListed(pendingNow.current);
    setError(null);
    const t = changeTree(d?.changes ?? []);
    if (first.current) {
      first.current = false;
      setClosed(closedAtStart(t));
    }
    const leaves = new Set(t.leaves);
    setSelected((sel) => new Set([...sel].filter((p) => leaves.has(p))));
    const list = filesOf(t);
    setCurrent((p) => {
      const i = list.findIndex((c) => c.path === p);
      if (i >= 0) {
        place.current = i;
        return p;
      }
      return list[Math.min(place.current, list.length - 1)]?.path ?? "";
    });
  }, [sandboxID]);
  const load = useCallback((): Promise<void> => {
    const p: Promise<void> = loadOnce(() => newest.current === p);
    newest.current = p;
    return p;
  }, [loadOnce]);

  useEffect(() => {
    void load();
  }, [load]);

  useEvents(
    { types: [EventTypes.review] },
    (ev) => {
      if (isOfSandbox(ev, sandbox)) {
        void load();
      }
    },
    () => void load(),
  );

  const show = useCallback(
    (path: string) => {
      place.current = Math.max(
        0,
        files.findIndex((c) => c.path === path),
      );
      setCurrent(path);
      setClosed((c) => openTo(c, path));
    },
    [files],
  );
  const step = (by: number) => {
    const next = files[at + by];
    if (next) {
      show(next.path);
    }
  };
  const mark = (c: api.ReviewChange, on: boolean) => {
    const next = new Set(viewed);
    if (on) {
      next.add(versionOf(c));
    } else {
      next.delete(versionOf(c));
    }
    viewedOf.set(sandboxID, next);
    setViewed(next);
    return next;
  };
  // The key v marks the file, and goes to the next one that has no mark.
  const markAndGo = (c: api.ReviewChange) => {
    if (viewed.has(versionOf(c))) {
      mark(c, false);
      return;
    }
    const next = mark(c, true);
    const rest = [...files.slice(at + 1), ...files.slice(0, at)].find((x) => !next.has(versionOf(x)));
    if (rest) {
      show(rest.path);
    }
  };
  const pick = (path: string) => {
    const i = tree.leaves.indexOf(path);
    if (i >= 0) {
      setSelected(toggled(tree, { from: i, to: i + 1 }, selected));
    }
  };

  const keys = useRef<(key: string) => boolean>(() => false);
  useEffect(() => {
    keys.current = (key) => {
      if (modalOpen()) {
        return false;
      }
      switch (key) {
        case "j":
          step(1);
          return true;
        case "k":
          step(-1);
          return true;
        case "v":
          if (change) {
            markAndGo(change);
          }
          return true;
        case "x":
          if (change && !busy) {
            pick(change.path);
          }
          return true;
      }
      return false;
    };
  });
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (keys.current(plainKey(e))) {
        e.preventDefault();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  const run = async (q: Question) => {
    setAsking(null);
    setBusy(true);
    setFailure(null);
    setResult(null);
    setUndone(null);
    const opts = { discard: q.discard, overwrite: !q.discard && overwrite, merge: !q.discard && merge };
    const r = await attempt(SandboxService.Apply(sandboxID, applyRequest(q.changes, q.paths, opts)));
    setOverwrite(false);
    setMerge(false);
    if (r.error) {
      setFailure({ title: "Cannot apply the changes", error: r.error });
    } else if (r.value) {
      setResult({ discard: q.discard, res: r.value, changes: q.changes });
    }
    // The buttons wait for the new list: until then, the tab shows changes
    // that are not there any more.
    await load();
    setBusy(false);
  };
  // undo waits until the workspace has the state from before the apply. The
  // changes then wait for a review again, so the list loads. When the user
  // opened another screen, a message on top of it tells an error.
  const undo = async (op: api.Operation) => {
    setUndoing("");
    setBusy(true);
    setFailure(null);
    const r = await attempt(SandboxService.Wait(op.id));
    if (!live.current) {
      if (r.error) {
        showError("Cannot undo the apply", r.error);
      }
      return;
    }
    if (r.error) {
      setFailure({ title: "Cannot undo the apply", error: r.error });
    } else {
      setResult(null);
      setUndone(r.value?.sandbox?.warnings ?? []);
    }
    await load();
    setBusy(false);
  };
  const question = (paths: string[], discard: boolean, partial = ""): Question => ({ discard, paths, changes: changesAt(changes, paths), partial });
  const selection = (discard: boolean) => question(requestPaths(tree, selected, discard), discard);
  const applyOne = (c: api.ReviewChange) => {
    // The user sees all lines of the file: the click is the answer.
    const seen = isFolder(c) || (patch?.version === versionOf(c) && patch.whole);
    const q = question([c.path], false, seen ? "" : c.path);
    if (seen && q.changes.length === 1 && !needsQuestion(c)) {
      void run(q);
    } else {
      setAsking(q);
    }
  };

  const choose = (v: View) => {
    setView(v);
    storeView(v);
  };
  const copyPatch = () => {
    const ok = !!patch && copyText(patch.text);
    showToast({ kind: ok ? "info" : "error", key: "copy-patch", title: ok ? "The patch is in the clipboard." : "Sandpit cannot copy the patch." });
  };

  const problems = result ? problemItems(result.res) : [];
  const conflicts = asking?.changes.filter((c) => !!c.conflict).length ?? 0;
  const look = asking && !asking.discard ? cautions(asking.changes, asking.partial) : [];
  const moved = !!asking && isMoved(asking.changes, changes, asking.paths);
  const totals = diff?.totals;
  const seenFiles = files.filter((c) => viewed.has(versionOf(c))).length;
  const picked = tree.leaves.filter((p) => selected.has(p)).length;
  // The number of the daemon is a few seconds old at most. When it is not
  // the number of the list, the sandbox made new changes.
  const stale = !!diff && !diff.truncated && !loading && pending !== listed && pending !== undefined && pending !== changes.length;
  const removed = change ? removedOver(changes, change.path) : "";
  const isViewed = !!change && viewed.has(versionOf(change));
  const all = { from: 0, to: tree.leaves.length };

  return (
    <div className="diff-tab" data-testid="diff-tab">
      {error ? <ErrorNote error={error} title="Cannot load the changes" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {result ? (
        <div className={`note ${problems.length > 0 ? "warn" : "info"}`} role="status" data-testid="apply-result">
          <div>
            <p>{applySummary(result.res, result.discard, result.changes)}</p>
            {problems.length > 0 ? (
              <ul className="plain-list">
                {problems.map((it, i) => (
                  <li key={`${it.path}\u0000${i}`}>
                    <Untrusted value={it.path} max={Limits.path} className="mono" />: <span className="badge warn">{cleanText(it.status, 20)}</span>{" "}
                    <Untrusted value={it.reason ?? ""} max={Limits.message} />
                  </li>
                ))}
              </ul>
            ) : null}
            {result.res.checkpoint_warning ? (
              <p className="hint" data-testid="apply-checkpoint-warning">
                <Untrusted value={result.res.checkpoint_warning} max={Limits.message} />
              </p>
            ) : null}
          </div>
          <div className="row">
            {result.res.checkpoint ? (
              <button type="button" className="btn small" onClick={() => setUndoing(result.res.checkpoint ?? "")} disabled={busy} data-testid="undo-apply-open">
                Undo the apply
              </button>
            ) : null}
            <button type="button" className="btn small" onClick={() => setResult(null)} aria-label="Close the note">
              Close
            </button>
          </div>
        </div>
      ) : null}
      {undone ? (
        <div className={`note ${undone.length > 0 ? "warn" : "info"}`} role="status" data-testid="undo-result">
          <div>
            <p>Sandpit undid the apply. The changes wait for a review again.</p>
            {undone.length > 0 ? (
              <ul className="plain-list">
                {undone.slice(0, 20).map((w, i) => (
                  <li key={i}>
                    <Untrusted value={w} max={Limits.message} />
                  </li>
                ))}
              </ul>
            ) : null}
          </div>
          <button type="button" className="btn small" onClick={() => setUndone(null)} aria-label="Close the note">
            Close
          </button>
        </div>
      ) : null}
      {diff?.truncated ? (
        <div className="note warn">
          <p>The sandbox has more changes than the daemon can list. Apply or discard these changes, then refresh.</p>
        </div>
      ) : null}
      {(diff?.warnings ?? []).map((w, i) => (
        <div className="note warn" key={`w${i}`}>
          <p>
            <Untrusted value={w} max={Limits.message} />
          </p>
        </div>
      ))}
      {hiddenNotes(diff).map((text) => (
        <div className="note info" key={text} data-testid="diff-hidden">
          <p>{text}</p>
        </div>
      ))}
      {stale ? (
        <div className="note info" role="status" data-testid="diff-stale">
          <p>The sandbox changed more files after you opened this list.</p>
          <button type="button" className="btn small" onClick={() => void load()}>
            Show the new changes
          </button>
        </div>
      ) : null}
      {changes.length === 0 ? (
        <div className="review-empty">
          <p className="muted" data-testid={diff ? "diff-empty" : undefined}>
            {diff ? "The sandbox has no changes that you did not apply." : error ? "" : "Loading the changes…"}
          </p>
          <button type="button" className="btn small" disabled={loading} onClick={() => void load()}>
            Refresh
          </button>
        </div>
      ) : (
        <div className="review">
          <section className="review-files" aria-label="Files of the review">
            <div className="review-bar">
              <input
                type="checkbox"
                aria-label="Select all changes"
                checked={picked === all.to}
                ref={(el) => {
                  if (el) {
                    el.indeterminate = picked > 0 && picked < all.to;
                  }
                }}
                disabled={busy}
                onChange={() => setSelected(toggled(tree, all, selected))}
              />
              <span className="grow" data-testid="diff-totals">
                {countText(changes)}{" "}
                {totals?.lines_added || totals?.lines_deleted ? (
                  <span className="nowrap">
                    <span className="add-count">+{totals.lines_added}</span> <span className="del-count">-{totals.lines_deleted}</span>
                  </span>
                ) : null}
              </span>
              <button type="button" className="btn small" disabled={busy || loading} onClick={() => void load()}>
                Refresh
              </button>
            </div>
            <ChangeList
              tree={tree}
              current={current}
              closed={closed}
              selected={selected}
              viewed={viewed}
              disabled={busy}
              onShow={show}
              onClosed={(path, c) => setClosed((s) => (c ? new Set(s).add(path) : new Set([...s].filter((p) => p !== path))))}
              onToggle={(n) => setSelected(toggled(tree, n, selected))}
            />
            <div className="review-foot">
              <span className="muted" data-testid="viewed-count">
                {picked > 0 ? `${countText(selection(true).changes)} selected` : `${seenFiles} of ${files.length} viewed`}
              </span>
              <div className="row">
                <button type="button" className="btn small primary" disabled={busy || picked === 0} onClick={() => setAsking(selection(false))}>
                  Apply selected
                </button>
                <button type="button" className="btn small danger" disabled={busy || picked === 0} onClick={() => setAsking(selection(true))}>
                  Discard selected
                </button>
              </div>
            </div>
          </section>
          {change ? (
            <section className="review-file" aria-label="Change" data-testid="change-view">
              <header className="review-head">
                <div className="review-title">
                  <h2>
                    <Untrusted value={change.path} max={Limits.path} className="mono" testId="shown-path" />
                  </h2>
                  <span className={`badge ${kindOf(change).style}`}>{kindOf(change).label}</span>
                  {(change.notes ?? []).map((n, i) => (
                    <span className="badge warn" key={i} title={noteOf(n).help || undefined}>
                      {noteOf(n).label}
                    </span>
                  ))}
                  {change.binary || (change.lines_added == null && change.lines_deleted == null) ? null : (
                    <span className="nowrap" data-testid="shown-lines">
                      <span className="add-count">+{change.lines_added ?? 0}</span> <span className="del-count">-{change.lines_deleted ?? 0}</span>
                    </span>
                  )}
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
                  <label className="check-inline" title="Mark the file as viewed (v)">
                    <input type="checkbox" checked={isViewed} onChange={(e) => mark(change, e.target.checked)} aria-keyshortcuts="v" /> Viewed
                  </label>
                  <span className="grow" />
                  <div className="segments" role="group" aria-label="View">
                    <button type="button" aria-pressed={view === "unified"} onClick={() => choose("unified")}>
                      Unified
                    </button>
                    <button type="button" aria-pressed={view === "split"} onClick={() => choose("split")}>
                      Split
                    </button>
                  </div>
                  <button type="button" className="btn small primary" disabled={busy || !!change.refused} onClick={() => applyOne(change)}>
                    Apply
                  </button>
                  <button
                    type="button"
                    className="btn small danger"
                    disabled={busy || removed !== ""}
                    title={removed ? `The sandbox removed the folder ${cleanText(removed, 200)}. Select the folder to discard this change.` : undefined}
                    onClick={() => setAsking(question([change.path], true))}
                  >
                    Discard
                  </button>
                  <Menu
                    label="More"
                    ariaLabel="More actions for this change"
                    items={[{ label: "Copy the patch", onSelect: copyPatch, disabled: patch?.version !== versionOf(change) || patch.text === "" }]}
                  />
                </div>
                {change.conflict ? (
                  <div className="note warn" data-testid="change-conflict">
                    <p>
                      <strong>Conflict:</strong> <Untrusted value={change.conflict} max={Limits.message} />
                    </p>
                  </div>
                ) : null}
                {change.refused ? (
                  <div className="note error" data-testid="change-refused">
                    <p>
                      <strong>Sandpit does not apply this change:</strong> <Untrusted value={change.refused} max={Limits.message} />
                    </p>
                  </div>
                ) : null}
              </header>
              <div className="review-lines" role="region" aria-label="Changed lines" tabIndex={0} key={versionOf(change)}>
                <FileDiff sandboxID={sandboxID} change={change} changes={changes} patches={patches} view={view} onReload={() => void load()} onPatch={setPatch} />
              </div>
            </section>
          ) : null}
        </div>
      )}
      {undoing ? <UndoApplyDialog sandbox={sandbox} checkpoint={undoing} onClose={() => setUndoing("")} onStarted={(op) => void undo(op)} /> : null}
      {asking ? (
        <ConfirmDialog
          title={asking.discard ? "Discard the changes?" : "Apply the changes?"}
          confirmLabel={asking.discard ? "Discard" : "Apply"}
          danger={asking.discard}
          onConfirm={() => void run(asking)}
          onCancel={() => {
            setAsking(null);
            setOverwrite(false);
            setMerge(false);
          }}
        >
          {asking.discard ? (
            <p>
              Sandpit removes {countText(asking.changes)} from the sandbox. The host workspace does not change. You cannot undo this.
            </p>
          ) : (
            <>
              <p>
                Sandpit copies {countText(asking.changes)} to the workspace{" "}
                <Untrusted value={diff?.workspace || sandbox.workspace || ""} max={Limits.path} className="mono" /> on the host.
              </p>
              {look.length > 0 ? (
                <div className="note warn" data-testid="ask-look">
                  <div>
                    <p>Look at {look.length === 1 ? "this file" : "these files"} before you apply the changes:</p>
                    <ul className="plain-list">
                      {look.slice(0, MaxCautions).map(({ change: c, reasons }) => (
                        <li key={c.path}>
                          <Untrusted value={c.path} max={Limits.path} className="mono" />: {reasons.join(" ")}
                        </li>
                      ))}
                      {look.length > MaxCautions ? <li>{look.length - MaxCautions} more</li> : null}
                    </ul>
                  </div>
                </div>
              ) : null}
              {conflicts > 0 ? (
                <>
                  <label className="check">
                    <input
                      type="checkbox"
                      checked={merge}
                      onChange={(e) => {
                        setMerge(e.target.checked);
                        setOverwrite(false);
                      }}
                      data-testid="merge"
                    />
                    <span>
                      Merge the text files in conflict. The host files then have the changes of both sides. When both sides changed the same
                      lines, Sandpit applies nothing.
                    </span>
                  </label>
                  <label className="check">
                    <input
                      type="checkbox"
                      checked={overwrite}
                      onChange={(e) => {
                        setOverwrite(e.target.checked);
                        setMerge(false);
                      }}
                      data-testid="overwrite"
                    />
                    <span>
                      Also apply the {plural(conflicts, "change", "changes")} in conflict. This replaces the changes on the host.
                    </span>
                  </label>
                </>
              ) : null}
            </>
          )}
          {moved ? (
            <div className="note warn" role="status" data-testid="ask-moved">
              <p>
                The changes in the sandbox are not the same any more. Sandpit does not {asking.discard ? "discard" : "apply"} a change that you did not see. Select
                Cancel, and look at the new changes.
              </p>
            </div>
          ) : null}
        </ConfirmDialog>
      ) : null}
    </div>
  );
}
