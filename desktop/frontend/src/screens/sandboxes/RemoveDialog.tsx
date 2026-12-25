// The question before the app removes one or more sandboxes. It names the
// sandboxes, tells which work goes away with their disks, and what stays on
// the host.

import { useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { cloneRemoveLines } from "../../lib/clone.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { isRunning } from "./model.ts";

/** MaxNames is the most names that the question lists. */
const MaxNames = 10;

export interface RemoveDialogProps {
  /** sandboxes are the sandboxes to remove, at least one. */
  sandboxes: readonly api.Sandbox[];
  /** onConfirm gets true when the user also removes the Git worktree of the one sandbox. */
  onConfirm: (worktree: boolean) => void;
  onCancel: () => void;
}

/** removeSandbox starts the remove that the user agreed to. It stops a running sandbox. */
export function removeSandbox(sb: api.Sandbox, worktree = false): PromiseLike<api.Operation | null> {
  const force = isRunning(sb) || String(sb.state) === "starting";
  return worktree ? SandboxService.RemoveWithWorktree(sb.id, force) : SandboxService.Remove(sb.id, force);
}

export function RemoveDialog({ sandboxes, onConfirm, onCancel }: RemoveDialogProps) {
  if (sandboxes.length === 1) {
    return <RemoveOne sandbox={sandboxes[0]} onConfirm={onConfirm} onCancel={onCancel} />;
  }
  return <RemoveMore sandboxes={sandboxes} onConfirm={() => onConfirm(false)} onCancel={onCancel} />;
}

function RemoveOne({ sandbox: sb, onConfirm, onCancel }: Omit<RemoveDialogProps, "sandboxes"> & { sandbox: api.Sandbox }) {
  const [worktree, setWorktree] = useState(false);
  const mode = String(sb.mode);
  return (
    <ConfirmDialog title="Remove the sandbox?" confirmLabel="Remove" danger onConfirm={() => onConfirm(worktree)} onCancel={onCancel}>
      <p>
        Sandpit removes the sandbox <strong><Untrusted value={sb.name} max={64} /></strong> and its disk.
        {isRunning(sb) ? " The sandbox runs now. Sandpit stops it first." : ""}
      </p>
      {mode === "review" ? <p className="muted">The changes that you did not apply go away with the sandbox.</p> : null}
      {cloneRemoveLines(sb).map((line) => (
        <p key={line} className="muted" data-testid="remove-clone">
          {line}
        </p>
      ))}
      {sb.history_gap ? (
        <p className="muted" data-testid="remove-history">
          <Untrusted value={sb.history_gap} max={400} /> To copy the conversations first, start the sandbox and stop it again.
        </p>
      ) : null}
      {sb.worktree ? (
        <>
          <label className="check">
            <input type="checkbox" checked={worktree} onChange={(e) => setWorktree(e.target.checked)} data-testid="remove-worktree" />
            <span>
              Remove also the Git worktree <Untrusted value={sb.workspace} max={Limits.path} className="mono" />
            </span>
          </label>
          <p className="muted">
            {worktree
              ? "Sandpit refuses this when the worktree has work that is lost: files that are not committed, or commits that no other branch has."
              : "The worktree and its branch stay on the host."}
          </p>
        </>
      ) : mode === "direct" ? (
        <p className="muted">The files in the workspace folder on the host stay.</p>
      ) : null}
    </ConfirmDialog>
  );
}

function RemoveMore({ sandboxes, onConfirm, onCancel }: Omit<RemoveDialogProps, "onConfirm"> & { onConfirm: () => void }) {
  const n = sandboxes.length;
  const running = sandboxes.filter(isRunning).length;
  const review = sandboxes.some((s) => s.mode === "review");
  const direct = sandboxes.some((s) => s.mode === "direct");
  const gaps = sandboxes.filter((s) => s.history_gap).length;
  // In a long list, the sandboxes with work in a clone come first, so that the
  // question names them.
  const lines = new Map(sandboxes.map((s) => [s.id, cloneRemoveLines(s)]));
  const loses = (s: api.Sandbox) => (lines.get(s.id) ?? []).length > 0;
  const list = n > MaxNames ? [...sandboxes.filter(loses), ...sandboxes.filter((s) => !loses(s))] : sandboxes;
  const moreLost = list.slice(MaxNames).filter(loses).length;
  return (
    <ConfirmDialog title={`Remove ${n} sandboxes?`} confirmLabel={`Remove ${n} sandboxes`} danger onConfirm={onConfirm} onCancel={onCancel}>
      <p>
        Sandpit removes these sandboxes and their disks.
        {running > 0 ? ` ${running === 1 ? "One of them runs" : `${running} of them run`} now. Sandpit stops ${running === 1 ? "it" : "them"} first.` : ""}
      </p>
      <ul className="remove-names" data-testid="remove-names">
        {list.slice(0, MaxNames).map((s) => (
          <li key={s.id}>
            <strong><Untrusted value={s.name} max={64} /></strong>
            {isRunning(s) ? <span className="muted"> (runs now)</span> : null}
            {s.mode === "review" ? <span className="muted"> (review mode)</span> : null}
            {lines.get(s.id)?.map((line) => (
              <div key={line} className="muted" data-testid="remove-clone">
                {line}
              </div>
            ))}
          </li>
        ))}
        {n > MaxNames ? <li>and {n - MaxNames} more{moreLost > 0 ? `, ${moreLost} of them with work in a clone that is lost` : ""}</li> : null}
      </ul>
      {review ? <p className="muted">The changes that you did not apply in review mode go away with the sandboxes.</p> : null}
      {gaps > 0 ? (
        <p className="muted" data-testid="remove-history">
          The history can miss the last conversations of {gaps === 1 ? "one of these sandboxes" : `${gaps} of these sandboxes`}. To copy the
          conversations first, start each sandbox and stop it again.
        </p>
      ) : null}
      {direct ? <p className="muted">The files in the workspace folders on the host stay.</p> : null}
    </ConfirmDialog>
  );
}
