// <ConfirmDialog> asks the user to agree to an action. Cancel has the
// focus, so that Enter does not agree by accident.

import type { ReactNode } from "react";
import { Modal } from "./Modal.tsx";

export interface ConfirmDialogProps {
  title: string;
  children: ReactNode;
  /** confirmLabel is the text of the button that agrees, for example "Remove". */
  confirmLabel: string;
  danger?: boolean;
  busy?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}

export function ConfirmDialog({ title, children, confirmLabel, danger, busy, onConfirm, onCancel }: ConfirmDialogProps) {
  return (
    <Modal
      title={title}
      onClose={onCancel}
      testId="confirm-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel} data-autofocus>
            Cancel
          </button>
          <button type="button" className={danger ? "btn danger solid" : "btn primary"} onClick={onConfirm} disabled={busy}>
            {confirmLabel}
          </button>
        </>
      }
    >
      {children}
    </Modal>
  );
}
