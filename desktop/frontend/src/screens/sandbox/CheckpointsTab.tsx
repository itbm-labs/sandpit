// The Checkpoints tab: the saved states of a sandbox. The user makes a
// checkpoint, compares it with the state of now, goes back to it, removes it,
// or makes a new sandbox from it (a fork).
//
// The names, the paths and the warnings come from the daemon, the workspace
// or the sandbox: they show only through <Untrusted>.

import { useEffect, useRef, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Menu } from "../../components/Menu.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { navigate, pathFor } from "../../lib/router.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { CheckpointCompare } from "./CheckpointCompare.tsx";
import { ForkDialog, NewCheckpointDialog, RestoreDialog } from "./CheckpointDialogs.tsx";
import { diskText, filesText, hasHostFiles, lastRestore, nameOf, newestFirst, reasonOf, restoreChoices } from "./checkpoints.ts";
import { isOfSandbox } from "./model.ts";
import "./checkpoints.css";

/** ListInterval is the time between two loads of the list. An event loads it at once. */
const ListInterval = 30_000;

/** maxWarnings is the most warnings of a restore or a checkpoint that the tab shows. */
const maxWarnings = 20;

type Dialog =
  | { kind: "new" }
  | { kind: "restore"; cp: api.Checkpoint; undo?: boolean }
  | { kind: "fork"; cp: api.Checkpoint | null }
  | { kind: "remove"; cp: api.Checkpoint };

/** Work is the operation that runs. */
interface Work {
  op: string;
  label: string;
  progress: string;
  cancelling: boolean;
}

export interface CheckpointsTabProps {
  sandbox: api.Sandbox;
  /** busy tells that the screen starts, stops or removes the sandbox. */
  busy: boolean;
}

export function CheckpointsTab({ sandbox: sb, busy }: CheckpointsTabProps) {
  const id = sb.id;
  const [list, setList] = useState<api.Checkpoint[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [comparing, setComparing] = useState("");
  const [work, setWork] = useState<Work | null>(null);
  const [restored, setRestored] = useState<{ text: string; warnings: string[] } | null>(null);
  const live = useRef(true);
  const cancelled = useRef("");
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const refresh = usePoll(async (signal) => {
    const r = await attempt(SandboxService.Checkpoints(id));
    if (signal.aborted) {
      return;
    }
    setError(r.error ?? null);
    if (!r.error) {
      setList(r.value ?? []);
    }
  }, ListInterval);
  useEvents(
    { types: [EventTypes.operation, EventTypes.review, EventTypes.sandboxState] },
    (ev) => {
      const text = (v: unknown) => (typeof v === "string" ? v : "");
      // An event can come after the end of the work, so it never brings the
      // line of the progress back.
      setWork((w) => (w && text(ev.data.id) === w.op ? { ...w, progress: cleanText(text(ev.data.progress), 200) } : w));
      if (isOfSandbox(ev, sb) || text(ev.data.target) === id) {
        refresh();
      }
    },
    refresh,
  );

  // follow waits for the end of an operation. When the user opened another
  // screen, a message on top of it tells the result.
  const follow = async (op: api.Operation, label: string, title: string, done: (op: api.Operation) => void) => {
    setDialog(null);
    setFailure(null);
    setRestored(null);
    setWork({ op: op.id, label, progress: "", cancelling: false });
    const r = await attempt(SandboxService.Wait(op.id));
    if (r.value) {
      done(r.value);
    } else if (r.error && (cancelled.current !== op.id || r.error.code !== Codes.conflict)) {
      // A restore that already changes the sandbox does not stop, and it can
      // still fail. Only the code conflict tells that the cancel worked.
      if (live.current) {
        setFailure({ title, error: r.error });
      } else {
        showError(title, r.error);
      }
    }
    if (live.current) {
      setWork((w) => (w?.op === op.id ? null : w));
      refresh();
    }
  };
  const cancel = async () => {
    if (!work) {
      return;
    }
    const op = work.op;
    const cancelling = (on: boolean) => setWork((w) => (w?.op === op ? { ...w, cancelling: on } : w));
    cancelled.current = op;
    cancelling(true);
    const r = await attempt(SandboxService.CancelCheckpoint(op));
    // A conflict tells that the operation has ended.
    if (r.error && r.error.code !== Codes.conflict && live.current) {
      cancelled.current = "";
      cancelling(false);
      setFailure({ title: "Cannot cancel", error: r.error });
    }
  };

  const created = (op: api.Operation) =>
    void follow(op, "Sandpit makes the checkpoint", "Cannot make the checkpoint", (end) => {
      showToast({
        kind: "ok",
        title: end.checkpoint ? `The checkpoint ${nameOf(end.checkpoint)} is ready.` : "The checkpoint is ready.",
        // For example, that the checkpoint has no copy of the workspace.
        message: (end.checkpoint?.warnings ?? []).slice(0, 3).join(" ") || undefined,
      });
    });
  const restoring = (cp: api.Checkpoint, undo: boolean) => (op: api.Operation) => {
    setComparing("");
    void follow(op, "Sandpit restores the checkpoint", "Cannot restore the checkpoint", (end) => {
      const text = undo ? "Sandpit undid the last restore." : `The sandbox is back to the checkpoint ${nameOf(cp)}.`;
      if (live.current) {
        setRestored({ text, warnings: end.sandbox?.warnings ?? [] });
      } else {
        showToast({ kind: "ok", title: text, message: (end.sandbox?.warnings ?? []).slice(0, 3).join(" ") || undefined });
      }
    });
  };
  const forked = (op: api.Operation) =>
    void follow(op, "Sandpit makes the new sandbox", "Cannot make the new sandbox", (end) => {
      const made = end.sandbox;
      showToast({
        kind: "ok",
        title: `The sandbox ${cleanText(made?.name, 64)} is ready.`,
        message: (made?.warnings ?? []).slice(0, 3).join(" ") || undefined,
        action: made ? { label: "Open the sandbox", run: () => navigate(pathFor("/sandboxes/:id", { id: made.id })) } : undefined,
      });
    });
  const remove = async (cp: api.Checkpoint) => {
    setDialog(null);
    setFailure(null);
    const r = await attempt(SandboxService.RemoveCheckpoint(id, cp.id));
    if (r.error && r.error.code !== Codes.notFound) {
      setFailure({ title: "Cannot delete the checkpoint", error: r.error });
    }
    refresh();
  };

  const wait = busy || work !== null;
  const undo = list ? lastRestore(list) : null;
  const compared = list?.find((c) => c.id === comparing);

  const status = (
    <>
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {work ? (
        <div className="note info" role="status" data-testid="checkpoint-work">
          <p>
            {work.label}…{work.cancelling ? <span className="muted"> Cancelling</span> : work.progress ? <span className="muted"> {work.progress}</span> : null}
          </p>
          <button type="button" className="btn small" onClick={() => void cancel()} disabled={work.cancelling}>
            Cancel
          </button>
        </div>
      ) : null}
    </>
  );
  const dialogs = (
    <>
      {dialog?.kind === "new" ? <NewCheckpointDialog sandbox={sb} checkpoints={list ?? []} onClose={() => setDialog(null)} onStarted={created} /> : null}
      {dialog?.kind === "restore" ? (
        <RestoreDialog
          sandbox={sb}
          checkpoint={dialog.cp}
          undo={dialog.undo}
          onClose={() => setDialog(null)}
          onStarted={restoring(dialog.cp, !!dialog.undo)}
          onCompare={
            comparing === dialog.cp.id
              ? undefined
              : () => {
                  setComparing(dialog.cp.id);
                  setDialog(null);
                }
          }
        />
      ) : null}
      {dialog?.kind === "fork" ? <ForkDialog sandbox={sb} checkpoint={dialog.cp} onClose={() => setDialog(null)} onStarted={forked} /> : null}
      {dialog?.kind === "remove" ? (
        <ConfirmDialog title={`Delete the checkpoint ${nameOf(dialog.cp)}?`} confirmLabel="Delete" danger onConfirm={() => void remove(dialog.cp)} onCancel={() => setDialog(null)}>
          <p>You cannot go back to this state any more. The sandbox and its workspace do not change.</p>
        </ConfirmDialog>
      ) : null}
    </>
  );

  if (list && compared) {
    return (
      <div className="checkpoints-tab" data-testid="checkpoints-tab">
        {status}
        <CheckpointCompare
          key={compared.id}
          sandbox={sb}
          checkpoints={list}
          checkpoint={compared}
          busy={wait}
          onClose={() => setComparing("")}
          onRestore={() => setDialog({ kind: "restore", cp: compared })}
        />
        {dialogs}
      </div>
    );
  }
  return (
    <div className="checkpoints-tab" data-testid="checkpoints-tab">
      <p className="muted cp-intro">
        A checkpoint is a saved state of the sandbox: its disk{hasHostFiles(sb) ? " and the files of the workspace" : ""}. You can compare it with the state of now, go back to it, or start a new
        sandbox from it.
      </p>
      <div className="tab-toolbar">
        <button type="button" className="btn primary" onClick={() => setDialog({ kind: "new" })} disabled={wait || !list} data-testid="checkpoint-create">
          New checkpoint
        </button>
        <button type="button" className="btn" onClick={() => setDialog({ kind: "fork", cp: null })} disabled={wait || !list} data-testid="fork-now">
          New sandbox from now
        </button>
        <span className="grow" />
        {undo && !restored ? (
          <button type="button" className="btn" onClick={() => setDialog({ kind: "restore", cp: undo, undo: true })} disabled={wait} data-testid="undo-restore">
            Undo the last restore
          </button>
        ) : null}
      </div>
      {status}
      {restored ? (
        <div className={`note ${restored.warnings.length > 0 ? "warn" : "info"}`} role="status" data-testid="restore-result">
          <div>
            <p>{restored.text}</p>
            {restored.warnings.length > 0 ? (
              <ul className="plain-list">
                {restored.warnings.slice(0, maxWarnings).map((w, i) => (
                  <li key={i}>
                    <Untrusted value={w} max={Limits.message} />
                  </li>
                ))}
              </ul>
            ) : null}
          </div>
          <div className="row">
            {undo ? (
              <button type="button" className="btn small" onClick={() => setDialog({ kind: "restore", cp: undo, undo: true })} disabled={wait} data-testid="undo-restore">
                Undo the last restore
              </button>
            ) : null}
            <button type="button" className="btn small" onClick={() => setRestored(null)} aria-label="Close the note">
              Close
            </button>
          </div>
        </div>
      ) : null}
      <ErrorNote error={error} title="Cannot load the checkpoints" />
      {!list ? (
        error ? null : (
          <p className="muted">Loading the checkpoints…</p>
        )
      ) : list.length === 0 ? (
        <div className="empty" data-testid="checkpoints-empty">
          <p>
            <strong>No checkpoints yet.</strong>
          </p>
          <p>Make one before the agent starts a large change. Sandpit also makes one before each {sb.mode === "review" ? "apply and before each restore" : "restore"}.</p>
        </div>
      ) : (
        <div className="table-wrap">
          <table className="table" data-mid="4" data-low="3">
            <thead>
              <tr>
                <th scope="col">Checkpoint</th>
                <th scope="col">Reason</th>
                <th scope="col" className="num">
                  Disk
                </th>
                <th scope="col" className="num">
                  Workspace
                </th>
                <th scope="col">Created</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {newestFirst(list).map((cp) => (
                <Row key={cp.id} sandbox={sb} checkpoint={cp} wait={wait} onDialog={setDialog} onCompare={() => setComparing(cp.id)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {dialogs}
    </div>
  );
}

interface RowProps {
  sandbox: api.Sandbox;
  checkpoint: api.Checkpoint;
  wait: boolean;
  onDialog: (d: Dialog) => void;
  onCompare: () => void;
}

function Row({ sandbox: sb, checkpoint: cp, wait, onDialog, onCompare }: RowProps) {
  const reason = reasonOf(cp);
  const warnings = cp.warnings ?? [];
  const name = nameOf(cp);
  return (
    <tr data-testid="checkpoint-row" data-id={cp.id}>
      <td>
        {cp.name ? (
          <strong>
            <Untrusted value={cp.name} max={64} className="cell-clip wide" />
          </strong>
        ) : null}
        <div className={cp.name ? "muted mono cp-id" : "mono"}>
          <Untrusted value={cp.id} max={64} />
        </div>
        {warnings.length > 0 ? (
          <details className="cp-notes">
            <summary>{plural(warnings.length, "note", "notes")}</summary>
            <ul className="plain-list">
              {warnings.slice(0, maxWarnings).map((w, i) => (
                <li key={i}>
                  <Untrusted value={w} max={Limits.message} />
                </li>
              ))}
            </ul>
          </details>
        ) : null}
      </td>
      <td>
        <span className={`badge ${reason.style}`} title={reason.help || undefined}>
          {reason.label}
        </span>
      </td>
      <td className="num">
        {diskText(cp) || <span className="muted">-</span>}
        {cp.disk?.shared ? (
          <div className="sub" title="The checkpoint and the sandbox use the same blocks of your disk. Only later changes need more space.">
            shared
          </div>
        ) : null}
      </td>
      <td className="num">{filesText(cp) || <span className="muted">-</span>}</td>
      <td>
        <Ago value={cp.created_at} />
      </td>
      <td className="actions-cell">
        <div className="actions">
          <button type="button" className="btn small" onClick={onCompare} disabled={wait} aria-label={`Compare ${name}`}>
            Compare
          </button>
          <button type="button" className="btn small" onClick={() => onDialog({ kind: "restore", cp })} disabled={wait || restoreChoices(sb, cp).length === 0} aria-label={`Restore ${name}`}>
            Restore…
          </button>
          <Menu
            label="More"
            ariaLabel={`More actions for ${name}`}
            disabled={wait}
            items={[
              {
                label: "New sandbox from this checkpoint…",
                onSelect: () => onDialog({ kind: "fork", cp }),
                disabled: !cp.disk,
                title: cp.disk ? undefined : "This checkpoint has no copy of the disk.",
              },
              { label: "Delete…", danger: true, onSelect: () => onDialog({ kind: "remove", cp }) },
            ]}
          />
        </div>
      </td>
    </tr>
  );
}
