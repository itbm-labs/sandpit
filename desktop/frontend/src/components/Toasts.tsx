// <Toasts> shows the messages of lib/toasts.ts in a corner of the window.
// The two lists are live regions that always exist, so that a screen reader
// reads each new message: an error at once, another message when it is
// idle. A message with no error goes away after ToastTime, but the time
// starts again when the pointer or the focus leaves the message.

import { useEffect, useState } from "react";
import { Limits } from "../lib/text.ts";
import { closeToast, type Toast, ToastTime, useToasts } from "../lib/toasts.ts";
import { Untrusted } from "./Untrusted.tsx";

function ToastItem({ toast }: { toast: Toast }) {
  const [held, setHeld] = useState(false);
  const stays = toast.kind === "error" || held;
  useEffect(() => {
    if (stays) {
      return;
    }
    const t = setTimeout(() => closeToast(toast.id), ToastTime);
    return () => clearTimeout(t);
  }, [stays, toast.id]);
  const action = toast.action;
  return (
    <div
      className={`toast ${toast.kind}`}
      data-testid="toast"
      data-kind={toast.kind}
      onMouseEnter={() => setHeld(true)}
      onMouseLeave={() => setHeld(false)}
      onFocus={() => setHeld(true)}
      onBlur={() => setHeld(false)}
    >
      <div className="toast-text">
        <p className="toast-title">
          <Untrusted value={toast.title} max={Limits.short} />
        </p>
        {toast.message ? (
          <p>
            <Untrusted value={toast.message} max={Limits.message} />
          </p>
        ) : null}
        {toast.hint ? (
          <p className="hint">
            <Untrusted value={toast.hint} max={Limits.message} />
          </p>
        ) : null}
      </div>
      <div className="toast-buttons">
        {action ? (
          <button
            type="button"
            className="btn small"
            onClick={() => {
              closeToast(toast.id);
              action.run();
            }}
          >
            {action.label}
          </button>
        ) : null}
        <button type="button" className="btn small" onClick={() => closeToast(toast.id)} aria-label="Close the message">
          Close
        </button>
      </div>
    </div>
  );
}

export function Toasts() {
  const toasts = useToasts();
  return (
    <div className="toasts" data-testid="toasts">
      <div role="log" aria-live="assertive" aria-atomic="false" aria-label="Errors" className="toast-list">
        {toasts
          .filter((t) => t.kind === "error")
          .map((t) => (
            <ToastItem key={t.id} toast={t} />
          ))}
      </div>
      <div role="log" aria-live="polite" aria-atomic="false" aria-label="Messages" className="toast-list">
        {toasts
          .filter((t) => t.kind !== "error")
          .map((t) => (
            <ToastItem key={t.id} toast={t} />
          ))}
      </div>
    </div>
  );
}
