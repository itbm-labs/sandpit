// <Menu> is a button that opens a short list of actions. The list has a
// fixed position under the button, so that a scrolled table does not cut
// it. It follows the button when the page scrolls. Escape and a click
// outside close it.

import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";

export interface MenuItem {
  label: string;
  onSelect: () => void;
  disabled?: boolean;
  danger?: boolean;
  /** title is a note on the item, for example why it is disabled. */
  title?: string;
}

export interface MenuProps {
  /** label is the text of the button. */
  label: string;
  /** ariaLabel names the button for screen readers. */
  ariaLabel?: string;
  items: readonly MenuItem[];
  disabled?: boolean;
}

export function Menu({ label, ariaLabel, items, disabled }: MenuProps) {
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ top: number; right: number } | null>(null);
  const button = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const id = useId();

  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    const place = () => {
      if (!button.current) {
        return;
      }
      const r = button.current.getBoundingClientRect();
      setPos({ top: r.bottom + 4, right: Math.max(8, window.innerWidth - r.right) });
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open]);

  useEffect(() => {
    if (!open) {
      return;
    }
    list.current?.querySelector<HTMLButtonElement>("button:not(:disabled)")?.focus();
    const close = () => setOpen(false);
    const onDown = (e: MouseEvent) => {
      if (!list.current?.contains(e.target as Node) && !button.current?.contains(e.target as Node)) {
        close();
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        close();
        button.current?.focus();
      }
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey, true);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey, true);
    };
  }, [open]);

  return (
    <>
      <button
        ref={button}
        type="button"
        className="btn small"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        aria-label={ariaLabel}
        disabled={disabled}
        onClick={() => setOpen((o) => !o)}
      >
        {label}
      </button>
      {open ? (
        <div
          ref={list}
          id={id}
          role="menu"
          className="menu"
          style={pos ? { top: pos.top, right: pos.right } : { visibility: "hidden" }}
        >
          {items.map((it) => (
            <button
              key={it.label}
              type="button"
              role="menuitem"
              className={it.danger ? "menu-item danger" : "menu-item"}
              disabled={it.disabled}
              title={it.title}
              onClick={() => {
                setOpen(false);
                it.onSelect();
              }}
            >
              {it.label}
            </button>
          ))}
        </div>
      ) : null}
    </>
  );
}
