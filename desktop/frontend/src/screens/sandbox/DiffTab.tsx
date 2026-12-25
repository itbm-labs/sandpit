// The Changes tab of a sandbox in review mode: the changes that the
// sandbox made and that the host workspace does not have yet. The user
// selects changes, and applies them to the workspace or discards them.
// Each apply sends the digests that the tab showed (expect), so the
// daemon refuses a change that is not the same any more. The patch sends
// the same digests: the daemon reads the sandbox again for the patch, and
// refuses it when the changes are not the changes of the list. So the
// patch shows the content that an apply of the same selection writes.
//
// The paths and the patch come from the guest. The file list shows them
// through <Untrusted>, and the patch is a <pre> of text nodes: one cleaned
// text node for each line. The tab never opens a path.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import {
  applyRequest,
  applySummary,
  expectFor,
  hiddenNotes,
  isOfSandbox,
  kindLabel,
  kindStyles,
  noteLabel,
  patchLines,
  problemItems,
} from "./model.ts";

export interface DiffTabProps {
  sandbox: api.Sandbox;
  /** onUnsupported tells that the daemon has no review API. */
  onUnsupported: () => void;
}

interface Patch {
  /** paths are the changes of the patch; empty means all. */
  paths: string[];
  text: string;
  truncated: boolean;
}

interface Result {
  discard: boolean;
  res: api.ReviewApplyResult;
}

function totalsText(t: api.ReviewTotals | undefined): string {
  if (!t) {
    return "";
  }
  const parts: string[] = [];
  if (t.added) {
    parts.push(`${t.added} added`);
  }
  if (t.modified) {
    parts.push(`${t.modified} modified`);
  }
  if (t.deleted) {
    parts.push(`${t.deleted} deleted`);
  }
  if (t.type_changed) {
    parts.push(`${t.type_changed} with a new type`);
  }
  let s = plural(t.files, "change", "changes");
  if (parts.length > 0) {
    s += `: ${parts.join(", ")}`;
  }
  if (t.lines_added || t.lines_deleted) {
    s += `. +${t.lines_added} -${t.lines_deleted} lines`;
  }
  if (t.conflicts) {
    s += `. ${plural(t.conflicts, "conflict", "conflicts")}`;
  }
  if (t.refused) {
    s += `. ${t.refused} refused`;
  }
  return s + ".";
}

export function DiffTab({ sandbox, onUnsupported }: DiffTabProps) {
  const [diff, setDiff] = useState<api.ReviewDiff | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [selected, setSelected] = useState<string[]>([]);
  const [patch, setPatch] = useState<Patch | null>(null);
  const [patchError, setPatchError] = useState<AppError | null>(null);
  const [asking, setAsking] = useState<"apply" | "discard" | null>(null);
  const [overwrite, setOverwrite] = useState(false);
  const [merge, setMerge] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<Result | null>(null);
  const [failure, setFailure] = useState<AppError | null>(null);
  const sandboxID = sandbox.id;
  // The screen can give a new onUnsupported at each render. The ref keeps
  // load the same, so that the tab does not load the changes again.
  const unsupported = useRef(onUnsupported);
  useEffect(() => {
    unsupported.current = onUnsupported;
  });

  const load = useCallback(async () => {
    const r = await attempt(SandboxService.Diff(sandboxID, null, true));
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
    setError(null);
    // A patch belongs to the digests of the list that it came from.
    setPatch(null);
    const paths = new Set((d?.changes ?? []).map((c) => c.path));
    setSelected((sel) => sel.filter((p) => paths.has(p)));
  }, [sandboxID]);

  const showPatch = useCallback(
    async (paths: string[]) => {
      setPatchError(null);
      const seen = expectFor(diff?.changes ?? [], paths);
      const r = await attempt(SandboxService.PatchSeen(sandboxID, paths.length > 0 ? paths : null, seen, -1));
      if (r.error) {
        setPatch(null);
        setPatchError(r.error);
        return;
      }
      setPatch({ paths, text: r.value?.text ?? "", truncated: !!r.value?.truncated });
    },
    [sandboxID, diff],
  );

  useEffect(() => {
    void load();
  }, [load]);

  useEvents(
    { types: [EventTypes.review] },
    (ev) => {
      if (isOfSandbox(ev, sandbox)) {
        void load();
        setPatch(null);
      }
    },
    () => void load(),
  );

  const changes = useMemo(() => diff?.changes ?? [], [diff]);
  const allSelected = changes.length > 0 && selected.length === changes.length;
  const chosen = changes.filter((c) => selected.includes(c.path));
  const conflicts = chosen.filter((c) => !!c.conflict).length;
  const lines = useMemo(() => patchLines(patch?.text ?? ""), [patch]);

  const toggle = (path: string) => setSelected((sel) => (sel.includes(path) ? sel.filter((p) => p !== path) : [...sel, path]));

  const run = async (discard: boolean) => {
    const paths = chosen.map((c) => c.path);
    setAsking(null);
    setBusy(true);
    setFailure(null);
    setResult(null);
    const r = await attempt(SandboxService.Apply(sandboxID, applyRequest(changes, paths, { discard, overwrite: !discard && overwrite, merge: !discard && merge })));
    setBusy(false);
    setOverwrite(false);
    setMerge(false);
    if (r.error) {
      setFailure(r.error);
    } else if (r.value) {
      setResult({ discard, res: r.value });
      setSelected([]);
      setPatch(null);
    }
    void load();
  };

  const problems = result ? problemItems(result.res) : [];

  return (
    <div className="diff-tab" data-testid="diff-tab">
      <div className="tab-toolbar">
        <button type="button" className="btn small primary" disabled={busy || chosen.length === 0} onClick={() => setAsking("apply")}>
          Apply selected
        </button>
        <button type="button" className="btn small danger" disabled={busy || chosen.length === 0} onClick={() => setAsking("discard")}>
          Discard selected
        </button>
        <button type="button" className="btn small" disabled={busy || chosen.length === 0} onClick={() => void showPatch(chosen.map((c) => c.path))}>
          Show the patch of the selection
        </button>
        <button type="button" className="btn small" disabled={busy} onClick={() => void load()}>
          Refresh
        </button>
        <span className="muted" data-testid="diff-totals">
          {diff ? totalsText(diff.totals) : "Loading the changes…"}
        </span>
      </div>
      {error ? <ErrorNote error={error} title="Cannot load the changes" /> : null}
      {failure ? <ErrorNote error={failure} title="Cannot apply the changes" onDismiss={() => setFailure(null)} /> : null}
      {result ? (
        <div className={`note ${problems.length > 0 ? "warn" : "info"}`} role="status" data-testid="apply-result">
          <div>
            <p>{applySummary(result.res, result.discard)}</p>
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
          </div>
          <button type="button" className="btn small" onClick={() => setResult(null)} aria-label="Close the note">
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
      <div className="table-wrap">
        <table className="table" data-testid="diff-table">
          <thead>
            <tr>
              <th scope="col">
                <input
                  type="checkbox"
                  aria-label="Select all changes"
                  checked={allSelected}
                  disabled={changes.length === 0 || busy}
                  onChange={() => setSelected(allSelected ? [] : changes.map((c) => c.path))}
                />
              </th>
              <th scope="col">Path</th>
              <th scope="col">Change</th>
              <th scope="col" className="num">
                Lines
              </th>
              <th scope="col" className="num">
                <span className="muted">Patch</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {changes.map((c, i) => {
              const name = cleanText(c.path, 120);
              const kind = typeof c.kind === "string" ? c.kind : "";
              return (
                <tr key={`${c.path}\u0000${i}`} data-testid="change-row" data-kind={Object.hasOwn(kindStyles, kind) ? kind : "unknown"}>
                  <td>
                    <input
                      type="checkbox"
                      aria-label={`Select ${name}`}
                      checked={selected.includes(c.path)}
                      disabled={busy}
                      onChange={() => toggle(c.path)}
                    />
                  </td>
                  <td>
                    <span className="cell-clip wide mono" data-testid="change-path">
                      <Untrusted value={c.path} max={Limits.path} />
                    </span>
                    {c.conflict ? (
                      <div className="sub" data-testid="change-conflict">
                        <Untrusted value={c.conflict} max={Limits.message} />
                      </div>
                    ) : null}
                    {c.refused ? (
                      <div className="sub" data-testid="change-refused">
                        <Untrusted value={c.refused} max={Limits.message} />
                      </div>
                    ) : null}
                  </td>
                  <td>
                    <div className="badges">
                      <span className={`badge ${Object.hasOwn(kindStyles, kind) ? kindStyles[kind] : ""}`}>{kindLabel(c.kind)}</span>
                      {c.conflict ? <span className="badge bad">Conflict</span> : null}
                      {c.refused ? <span className="badge bad">Refused</span> : null}
                      {c.binary ? <span className="badge">Binary</span> : null}
                      {(c.notes ?? []).map((n, j) => (
                        <span className="badge warn" key={`n${j}`}>
                          {noteLabel(n)}
                        </span>
                      ))}
                    </div>
                  </td>
                  <td className="num">
                    {c.binary || (c.lines_added == null && c.lines_deleted == null) ? (
                      <span className="muted">-</span>
                    ) : (
                      <>
                        <span className="add-count">+{c.lines_added ?? 0}</span> <span className="del-count">-{c.lines_deleted ?? 0}</span>
                      </>
                    )}
                  </td>
                  <td>
                    <div className="actions">
                      <button type="button" className="btn small" onClick={() => void showPatch([c.path])} aria-label={`Show the patch of ${name}`}>
                        Show
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
            {changes.length === 0 ? (
              <tr>
                <td colSpan={5} className="empty" data-testid="diff-empty">
                  {diff ? "The sandbox has no changes that you did not apply." : error ? "-" : "Loading…"}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
      {patchError ? <ErrorNote error={patchError} title="Cannot load the patch" onDismiss={() => setPatchError(null)} /> : null}
      {patch ? (
        <section className="patch-view" data-testid="patch-view">
          <div className="row">
            <h2 className="grow">
              {patch.paths.length === 1 ? (
                <>
                  Patch of <Untrusted value={patch.paths[0]} max={Limits.path} className="mono" />
                </>
              ) : (
                `Patch of ${plural(patch.paths.length, "change", "changes")}`
              )}
            </h2>
            <button type="button" className="btn small" onClick={() => setPatch(null)}>
              Close the patch
            </button>
          </div>
          {patch.truncated || lines.more > 0 ? (
            <p className="muted" data-testid="patch-cut">
              The patch is too large to show in full. To see all of it, run <code>sandpit diff</code> with the name of the sandbox in a
              terminal on the host.
            </p>
          ) : null}
          <pre className="patch" data-testid="patch">
            {lines.lines.map((l, i) => (
              <span key={i} className={`pl ${l.cls}`}>
                {l.text}
                {"\n"}
              </span>
            ))}
            {lines.lines.length === 0 ? <span className="muted">The patch is empty.</span> : null}
          </pre>
        </section>
      ) : null}
      {asking ? (
        <ConfirmDialog
          title={asking === "apply" ? "Apply the changes?" : "Discard the changes?"}
          confirmLabel={asking === "apply" ? "Apply" : "Discard"}
          danger={asking === "discard"}
          onConfirm={() => void run(asking === "discard")}
          onCancel={() => {
            setAsking(null);
            setOverwrite(false);
            setMerge(false);
          }}
        >
          {asking === "apply" ? (
            <>
              <p>
                Sandpit copies {plural(chosen.length, "change", "changes")} to the workspace{" "}
                <Untrusted value={diff?.workspace || sandbox.workspace || ""} max={Limits.path} className="mono" /> on the host.
              </p>
              {conflicts > 0 ? (
                <>
                  <label className="row">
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
                  <label className="row">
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
          ) : (
            <p>
              Sandpit removes {plural(chosen.length, "change", "changes")} from the sandbox. The host workspace does not change. You cannot
              undo this.
            </p>
          )}
        </ConfirmDialog>
      ) : null}
    </div>
  );
}
