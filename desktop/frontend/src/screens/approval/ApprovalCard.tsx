// <ApprovalCard> shows one item of the approval queue: what the sandbox
// asks for or what happened, the details, the time that is left and the
// buttons. Each text of the item goes through <Untrusted>. The buttons
// stay disabled until armed is true (see useArm).

import { useEffect, useState } from "react";
import { Untrusted } from "../../components/Untrusted.tsx";
import type { ApprovalItem } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { type Button, buttonsFor, countdown, detailsFor, expiresAt, messageOf, secondsLeft, titleFor, warningOf } from "./model.ts";
import "./approval.css";

export interface ApprovalCardProps {
  item: ApprovalItem;
  /** armed enables the buttons. */
  armed: boolean;
  /** busy tells that an action of this item has not ended. */
  busy: boolean;
  /** now is the time in milliseconds, for the countdown. */
  now: number;
  onAction: (b: Button) => void;
}

export function ApprovalCard({ item, armed, busy, now, onAction }: ApprovalCardProps) {
  const buttons = buttonsFor(item);
  const left = secondsLeft(expiresAt(item), now);
  const warning = warningOf(item);
  const message = messageOf(item);
  const notes = buttons.filter((b) => b.note).map((b) => b.note as string);
  const title = titleFor(item);
  return (
    <article className="approval-card" data-testid="approval-item" data-id={item.id} data-kind={item.kind} aria-label={title}>
      <header>
        <h2>{title}</h2>
        {left !== null ? (
          <span className="badge warn" data-testid="approval-countdown" title="The time until the request ends">
            {countdown(left)}
          </span>
        ) : null}
      </header>
      {message ? (
        <p className="approval-message">
          <Untrusted value={message} max={Limits.message} />
        </p>
      ) : null}
      <dl className="approval-details">
        {detailsFor(item).map((d) => (
          <div key={d.label}>
            <dt>{d.label}</dt>
            <dd>
              <Untrusted
                value={d.value}
                max={d.max}
                className={[d.mono ? "mono" : "", d.block ? "approval-block" : ""].filter(Boolean).join(" ") || undefined}
                testId={`approval-${d.label.toLowerCase().replace(/ /g, "-")}`}
              />
            </dd>
          </div>
        ))}
      </dl>
      {warning ? (
        <div className="note warn" data-testid="approval-warning">
          <p>
            <Untrusted value={warning} max={Limits.message} />
          </p>
        </div>
      ) : null}
      <div className="approval-buttons" role="group" aria-label="Answer">
        {buttons.map((b) => (
          <button
            key={b.id}
            type="button"
            className={["btn", b.primary ? "primary" : "", b.danger ? "danger" : ""].filter(Boolean).join(" ")}
            disabled={!armed || busy}
            onClick={() => onAction(b)}
            data-testid={`approval-${b.id}`}
          >
            {b.label}
          </button>
        ))}
      </div>
      {notes.map((n) => (
        <p key={n} className="muted approval-note">
          {n}
        </p>
      ))}
    </article>
  );
}

/** useNow returns the time in milliseconds, and changes it every second. */
export function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  return now;
}
