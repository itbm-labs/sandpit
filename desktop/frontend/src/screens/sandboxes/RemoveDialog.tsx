// The question before the app removes one or more sandboxes. It names the
// sandboxes and tells what the user loses.

import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import type { api } from "../../lib/services.ts";
import { isRunning } from "./model.ts";

/** MaxNames is the most names that the question lists. */
const MaxNames = 10;

export interface RemoveDialogProps {
  /** sandboxes are the sandboxes to remove, at least one. */
  sandboxes: readonly api.Sandbox[];
  onConfirm: () => void;
  onCancel: () => void;
}

export function RemoveDialog({ sandboxes, onConfirm, onCancel }: RemoveDialogProps) {
  const n = sandboxes.length;
  const running = sandboxes.filter(isRunning).length;
  const review = sandboxes.some((s) => s.mode === "review");
  const direct = sandboxes.some((s) => s.mode === "direct");
  if (n === 1) {
    return (
      <ConfirmDialog title="Remove the sandbox?" confirmLabel="Remove" danger onConfirm={onConfirm} onCancel={onCancel}>
        <p>
          Sandpit removes the sandbox <strong><Untrusted value={sandboxes[0].name} max={64} /></strong> and its disk.
          {running > 0 ? " The sandbox runs now. Sandpit stops it first." : ""}
        </p>
        {review ? <p className="muted">The changes that you did not apply go away with the sandbox.</p> : null}
        {direct ? <p className="muted">The files in the workspace folder on the host stay.</p> : null}
      </ConfirmDialog>
    );
  }
  return (
    <ConfirmDialog title={`Remove ${n} sandboxes?`} confirmLabel={`Remove ${n} sandboxes`} danger onConfirm={onConfirm} onCancel={onCancel}>
      <p>
        Sandpit removes these sandboxes and their disks.
        {running > 0 ? ` ${running === 1 ? "One of them runs" : `${running} of them run`} now. Sandpit stops ${running === 1 ? "it" : "them"} first.` : ""}
      </p>
      <ul className="remove-names" data-testid="remove-names">
        {sandboxes.slice(0, MaxNames).map((s) => (
          <li key={s.id}>
            <strong><Untrusted value={s.name} max={64} /></strong>
            {isRunning(s) ? <span className="muted"> (runs now)</span> : null}
            {s.mode === "review" ? <span className="muted"> (review mode)</span> : null}
          </li>
        ))}
        {n > MaxNames ? <li>and {n - MaxNames} more</li> : null}
      </ul>
      {review ? <p className="muted">The changes that you did not apply in review mode go away with the sandboxes.</p> : null}
      {direct ? <p className="muted">The files in the workspace folders on the host stay.</p> : null}
    </ConfirmDialog>
  );
}
