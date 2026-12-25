// <RemoveDialog> asks before the app removes a sandbox. It tells which work
// goes away with the disk, and what stays on the host.

import { useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { cloneRemoveLines } from "../../lib/clone.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { isRunning } from "./model.ts";

export interface RemoveDialogProps {
  sandbox: api.Sandbox;
  /** onConfirm gets true when the user also removes the Git worktree. */
  onConfirm: (worktree: boolean) => void;
  onCancel: () => void;
}

/** removeSandbox starts the remove that the user agreed to. It stops a running sandbox. */
export function removeSandbox(sb: api.Sandbox, worktree: boolean): PromiseLike<api.Operation | null> {
  const force = isRunning(sb) || String(sb.state) === "starting";
  return worktree ? SandboxService.RemoveWithWorktree(sb.id, force) : SandboxService.Remove(sb.id, force);
}

export function RemoveDialog({ sandbox: sb, onConfirm, onCancel }: RemoveDialogProps) {
  const [worktree, setWorktree] = useState(false);
  const mode = String(sb.mode);
  return (
    <ConfirmDialog title="Remove the sandbox?" confirmLabel="Remove" danger onConfirm={() => onConfirm(worktree)} onCancel={onCancel}>
      <p>
        Sandpit removes the sandbox{" "}
        <strong>
          <Untrusted value={sb.name} max={64} />
        </strong>{" "}
        and its disk.
        {isRunning(sb) ? " The sandbox runs now. Sandpit stops it first." : ""}
      </p>
      {mode === "review" ? <p className="muted">The changes that you did not apply go away with the sandbox.</p> : null}
      {cloneRemoveLines(sb).map((line) => (
        <p key={line} className="muted" data-testid="remove-clone">
          {line}
        </p>
      ))}
      {sb.worktree ? (
        <>
          <label className="row">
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
