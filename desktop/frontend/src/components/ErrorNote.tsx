// <ErrorNote> shows an error of a call: the message and the hint. Both
// texts come from the Go side and pass through <Untrusted>.

import type { AppError } from "../lib/errors.ts";
import { Limits } from "../lib/text.ts";
import { Untrusted } from "./Untrusted.tsx";

export interface ErrorNoteProps {
  error: AppError | null | undefined;
  /** title is the action that failed, for example "Cannot stop the sandbox". */
  title?: string;
  onDismiss?: () => void;
}

export function ErrorNote({ error, title, onDismiss }: ErrorNoteProps) {
  if (!error) {
    return null;
  }
  return (
    <div className="note error" role="alert" data-testid="error-note" data-code={error.code}>
      <div>
        <p>
          {title ? <strong>{title}: </strong> : null}
          <Untrusted value={error.message} max={Limits.message} />
        </p>
        {error.hint ? (
          <p className="hint">
            <Untrusted value={error.hint} max={Limits.message} />
          </p>
        ) : null}
      </div>
      {onDismiss ? (
        <button type="button" className="btn small" onClick={onDismiss} aria-label="Close the error message">
          Close
        </button>
      ) : null}
    </div>
  );
}
