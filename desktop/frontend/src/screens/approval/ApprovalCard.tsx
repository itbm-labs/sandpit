// <ApprovalCard> shows one item of the approval queue: who asks and for
// what, the details that the user needs for an answer, and the buttons with
// the time that is left. The other details are folded. Each text of the item
// goes through <Untrusted>. The buttons stay disabled until armed is true
// (see useArm).
//
// The buttons are in a part of their own at the end of the card. In the
// approval window only the part above them scrolls, so that the user always
// sees each answer. In the Approvals view the page scrolls: the headline then
// stays at the upper edge and the buttons at the lower edge while the card is
// in view. The buttons never show with no headline, because a user must not
// answer a request that is not on the screen.
//
// A kit approval also shows <KitApproval>: the new permissions, a box for
// each optional capability type and the kept volumes. The types that the
// user turns off go with an allow (Button.reject).

import { type ReactNode, type Ref, useEffect, useRef, useState } from "react";
import { KitApproval } from "../../components/KitApproval.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import type { ApprovalItem } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import {
  type Button,
  buttonsFor,
  countdown,
  type Detail,
  detailsFor,
  expiresAt,
  headlineOf,
  headlineText,
  isApproval,
  Kinds,
  messageOf,
  scopeOf,
  secondsLeft,
  SoonSeconds,
  warningOf,
} from "./model.ts";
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
  /** heading is the level of the headline. */
  heading?: "h1" | "h3";
  /** extra shows above the buttons, for example the number of the other items. */
  extra?: ReactNode;
  /** bodyRef gets the part above the buttons in the approval window. It scrolls, so the keyboard can reach it. */
  bodyRef?: Ref<HTMLDivElement>;
  /** onFold runs after the user opens or closes the other details. */
  onFold?: () => void;
  /**
   * autoFocus gives the focus to the button with Button.focus when the
   * buttons arm. The approval window sets it for its top item.
   */
  autoFocus?: boolean;
}

export function ApprovalCard({
  item,
  armed,
  busy,
  now,
  onAction,
  heading: Heading = "h3",
  extra,
  bodyRef,
  onFold,
  autoFocus = false,
}: ApprovalCardProps) {
  const buttons = buttonsFor(item);
  const isKit = item.kind === Kinds.kit;
  // off are the optional capability types of a kit approval that the user
  // turned off.
  const [off, setOff] = useState<string[]>([]);
  const focusRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (autoFocus && armed && !busy) {
      focusRef.current?.focus();
    }
  }, [autoFocus, armed, busy]);
  const act = (b: Button) => {
    onAction(isKit && b.decision === "allow" ? { ...b, reject: [...off] } : b);
  };
  const left = secondsLeft(expiresAt(item), now);
  const warning = warningOf(item);
  const scope = scopeOf(item);
  const message = messageOf(item);
  const notes = buttons.filter((b) => b.note).map((b) => b.note as string);
  const details = detailsFor(item);
  const folded = details.filter((d) => d.fold);
  const headline = (
    <Heading className={bodyRef ? "approval-headline" : "approval-headline stays"} data-testid="approval-headline">
      {headlineOf(item).map((p, i) =>
        typeof p === "string" ? (
          p
        ) : (
          <strong key={i}>
            <Untrusted value={p.value} max={p.max} />
          </strong>
        ),
      )}
    </Heading>
  );
  const parts = (
    <>
      <div
        className="approval-body"
        ref={bodyRef}
        {...(bodyRef ? { tabIndex: 0, role: "group", "aria-label": "Request" } : {})}
      >
        <div className="approval-content">
          {bodyRef ? headline : null}
          {message ? (
            <p className="approval-message">
              <Untrusted value={message} max={Limits.message} />
            </p>
          ) : null}
          <Details list={details.filter((d) => !d.fold)} />
          {isKit ? (
            <KitApproval
              kit={item.approval?.kit}
              more={item.kit_more ?? 0}
              off={off}
              disabled={!armed || busy}
              heading={Heading === "h1" ? "h2" : "h4"}
              onToggle={(type, on) => setOff((list) => (on ? list.filter((t) => t !== type) : list.includes(type) ? list : [...list, type]))}
            />
          ) : null}
          {warning ? (
            <div className="note warn" data-testid="approval-warning">
              <p>
                <Untrusted value={warning} max={Limits.message} />
              </p>
            </div>
          ) : null}
          {scope ? (
            <p className="muted approval-note" data-testid="approval-scope">
              <Untrusted value={scope} max={Limits.message} />
            </p>
          ) : null}
          {notes.map((n) => (
            <p key={n} className="muted approval-note">
              {n}
            </p>
          ))}
          {folded.length > 0 ? (
            <details className="approval-more" onToggle={onFold} data-testid="approval-details">
              <summary>More details</summary>
              <Details list={folded} />
            </details>
          ) : null}
        </div>
      </div>
      <div className="approval-foot">
        {extra}
        <div className="approval-buttons" role="group" aria-label="Answer">
          {buttons.map((b) => (
            <button
              key={b.id}
              type="button"
              className={["btn", b.primary ? "primary" : "", b.danger ? "danger" : ""].filter(Boolean).join(" ")}
              disabled={!armed || busy}
              onClick={() => act(b)}
              ref={b.focus ? focusRef : undefined}
              data-testid={`approval-${b.id}`}
            >
              {b.label}
            </button>
          ))}
        </div>
        {left !== null ? (
          <p className="approval-note">
            {isApproval(item) ? "With no answer, Sandpit denies the request in " : "This item goes away in "}
            <strong
              className={left <= SoonSeconds ? "approval-time soon" : "approval-time"}
              role="timer"
              aria-label="Time that is left"
              data-testid="approval-countdown"
            >
              {countdown(left)}
            </strong>
            .
          </p>
        ) : null}
      </div>
    </>
  );
  return (
    <article
      className="approval-card"
      data-testid="approval-item"
      data-id={item.id}
      data-kind={item.kind}
      data-armed={armed ? "true" : "false"}
      aria-label={headlineText(item)}
    >
      {bodyRef ? (
        parts
      ) : (
        <>
          {headline}
          <div className="approval-rest">{parts}</div>
        </>
      )}
    </article>
  );
}

function Details({ list }: { list: readonly Detail[] }) {
  if (list.length === 0) {
    return null;
  }
  return (
    <dl className="approval-details">
      {list.map((d) => (
        <div key={d.label}>
          <dt>{d.label}</dt>
          <dd>
            <Untrusted
              value={d.value}
              max={d.max}
              multiline={d.multiline}
              className={[d.mono ? "mono" : "", d.block ? "approval-block" : ""].filter(Boolean).join(" ") || undefined}
              testId={`approval-${d.label.toLowerCase().replace(/ /g, "-")}`}
            />
          </dd>
        </div>
      ))}
    </dl>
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
