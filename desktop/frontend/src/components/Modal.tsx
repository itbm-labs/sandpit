// <Modal> is a dialog in the page, for forms and questions that do not
// need a native dialog. The title and the buttons always show; only the
// part between them scrolls. A line over the buttons tells that this part
// has more content below.
//
// The focus goes to the first field, or to the element with data-autofocus.
// It stays in the dialog, and goes back to the element that opened the
// dialog. Escape closes the dialog. A click beside the dialog closes it only
// while the user has changed nothing in it, so that a wrong click does not
// throw away typed values.
//
// A dialog can open another one. The keys then go to the one on top.

import { type ReactNode, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

export interface ModalProps {
  title: string;
  children: ReactNode;
  /** footer holds the buttons. */
  footer?: ReactNode;
  onClose: () => void;
  /** wide makes more room, for a form with many fields. */
  wide?: boolean;
  /** className is one more class of the dialog. */
  className?: string;
  /** hideTitle keeps the title only for a screen reader. */
  hideTitle?: boolean;
  /**
   * beside tells when a click beside the dialog closes it: only while the
   * user has changed nothing (the default), always, or never, for example
   * while a login waits.
   */
  beside?: "unchanged" | "always" | "never";
  testId?: string;
}

// stack has the open dialogs. The last one is on top.
const stack: HTMLElement[] = [];

/** modalOpen tells if a dialog is open. */
export function modalOpen(): boolean {
  return stack.length > 0;
}

const candidates =
  'a[href], button:not(:disabled), input:not(:disabled):not([type="hidden"]), select:not(:disabled), textarea:not(:disabled), summary, [tabindex]';

function visible(el: HTMLElement): boolean {
  return typeof el.checkVisibility === "function" ? el.checkVisibility({ visibilityProperty: true }) : el.closest("[hidden]") === null;
}

// Tab goes only to the selected option of a group of radio buttons.
function otherOption(el: HTMLElement, all: HTMLElement[]): boolean {
  return (
    el instanceof HTMLInputElement &&
    el.type === "radio" &&
    !el.checked &&
    all.some((o) => o instanceof HTMLInputElement && o.type === "radio" && o.name === el.name && o.checked)
  );
}

/** tabStops returns the elements of a dialog that Tab goes to, in order. */
function tabStops(box: HTMLElement): HTMLElement[] {
  const all = Array.from(box.querySelectorAll<HTMLElement>(candidates)).filter((el) => el.tabIndex >= 0 && visible(el));
  return all.filter((el) => !otherOption(el, all));
}

// The messages (Toasts.tsx) and the list of a menu are on top of a dialog,
// and the user can use them.
function mayHaveFocus(el: Node, box: HTMLElement): boolean {
  return box.contains(el) || (el instanceof Element && el.closest(".toasts, .menu") !== null);
}

function giveBack(to: HTMLElement | null): void {
  to?.focus();
  if (to && document.activeElement === to) {
    return;
  }
  // The element is gone or disabled. The page then has the focus, so that
  // the next Tab starts in the screen and not at the top of the window.
  document.querySelector<HTMLElement>("main")?.focus();
}

export function Modal({ title, children, footer, onClose, wide, className, hideTitle, beside = "unchanged", testId }: ModalProps) {
  const ref = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const changed = useRef(false);
  const [held, setHeld] = useState(false);
  const titleId = useId();
  const closeRef = useRef(onClose);
  useEffect(() => {
    closeRef.current = onClose;
  });

  useEffect(() => {
    const box = ref.current;
    if (!box) {
      return;
    }
    const prev = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    stack.push(box);
    const onTop = () => stack[stack.length - 1] === box;
    let last: HTMLElement | null = null;
    const first = () => {
      const stops = tabStops(box);
      (stops.find((el) => body.current?.contains(el)) ?? stops[0] ?? box).focus();
    };
    const wanted = box.querySelector<HTMLElement>("[data-autofocus]");
    if (wanted) {
      wanted.focus();
    } else {
      first();
    }
    last = document.activeElement instanceof HTMLElement ? document.activeElement : null;

    const onKey = (e: KeyboardEvent) => {
      if (!onTop() || e.defaultPrevented || e.isComposing) {
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        closeRef.current();
        return;
      }
      if (e.key !== "Tab") {
        return;
      }
      const stops = tabStops(box);
      const at = document.activeElement;
      const inside = at !== null && box.contains(at);
      if (stops.length === 0) {
        e.preventDefault();
        box.focus();
      } else if (!inside || at === box || at === stops[e.shiftKey ? 0 : stops.length - 1]) {
        e.preventDefault();
        stops[e.shiftKey ? stops.length - 1 : 0].focus();
      }
    };
    const onFocus = (e: FocusEvent) => {
      if (!onTop() || !(e.target instanceof HTMLElement)) {
        return;
      }
      if (mayHaveFocus(e.target, box)) {
        last = e.target;
      } else if (last?.isConnected) {
        last.focus();
      } else {
        first();
      }
    };
    // A button of the form can also change a value, for example the button
    // that selects a folder.
    const onChange = () => {
      changed.current = true;
    };
    const onClick = (e: MouseEvent) => {
      if (e.target instanceof Element && e.target.closest("button") && body.current?.contains(e.target)) {
        changed.current = true;
      }
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("focusin", onFocus);
    box.addEventListener("input", onChange);
    box.addEventListener("change", onChange);
    box.addEventListener("click", onClick);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("focusin", onFocus);
      box.removeEventListener("input", onChange);
      box.removeEventListener("change", onChange);
      box.removeEventListener("click", onClick);
      stack.splice(stack.indexOf(box), 1);
      giveBack(prev);
    };
  }, []);

  // A long text with no field in it must scroll with the keys too.
  useLayoutEffect(() => {
    const el = body.current;
    if (!el) {
      return;
    }
    if (el.scrollHeight > el.clientHeight && tabStops(el).length === 0) {
      el.tabIndex = 0;
    } else {
      el.removeAttribute("tabindex");
    }
  });

  // The attribute data-more tells the CSS that there is more below. The
  // content can grow with no render of the dialog, for example when the user
  // opens a section.
  useLayoutEffect(() => {
    const el = body.current;
    if (!el) {
      return;
    }
    const look = () => {
      el.dataset.more = String(el.scrollHeight - el.scrollTop - el.clientHeight > 2);
    };
    look();
    el.addEventListener("scroll", look, { passive: true });
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(look);
    for (const part of [el, ...el.children]) {
      ro?.observe(part);
    }
    return () => {
      el.removeEventListener("scroll", look);
      ro?.disconnect();
    };
  });

  return createPortal(
    <div
      className="backdrop"
      onMouseDown={(e) => {
        if (e.target !== e.currentTarget) {
          return;
        }
        // The field in use keeps the focus.
        e.preventDefault();
        if (beside === "never" || (beside === "unchanged" && changed.current)) {
          setHeld(true);
        } else {
          onClose();
        }
      }}
    >
      <div
        className={["dialog", wide ? "wide" : "", className ?? ""].filter(Boolean).join(" ")}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        ref={ref}
        data-testid={testId}
      >
        <h2 id={titleId} className={hideTitle ? "sr-only" : undefined}>
          {title}
        </h2>
        <div className="dialog-body" ref={body}>
          {children}
        </div>
        {held ? (
          <p className="dialog-held" role="status">
            This window stays open. Press Esc to close it.
          </p>
        ) : null}
        {footer ? <div className="dialog-foot">{footer}</div> : null}
      </div>
    </div>,
    document.body,
  );
}
