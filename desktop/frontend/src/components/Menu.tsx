// <Menu> is a button that opens a short list of actions. The list is on top
// of the page, at the button, so that a scrolled table does not cut it.
// It follows the button when the page scrolls. Escape and a click outside
// close it. The list is an element of the dialog or of the main part that has
// the button, because a screen reader reads nothing outside an open dialog.
// <ContextMenu> is the same list at the place of a right click.
//
// The keys are those of a menu in a native app: the arrow keys, Home and End
// move, a letter goes to the next item that starts with it, and Tab closes
// the menu. An action starts after the button has the focus again, so that a
// dialog that the action opens can give the focus back to the button.

import { type KeyboardEvent as ReactKeyboardEvent, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

export interface MenuItem {
  label: string;
  onSelect: () => void;
  disabled?: boolean;
  danger?: boolean;
  /** title is a note on the item, for example why it is disabled. */
  title?: string;
  /** keys are the keys that do the same, for example "Ctrl+C" or "Meta+C". */
  keys?: string;
}

export interface MenuProps {
  /** label is the text of the button. */
  label: string;
  /** ariaLabel names the button for screen readers. */
  ariaLabel?: string;
  items: readonly MenuItem[];
  disabled?: boolean;
  /** large makes the button as large as the button beside a field. */
  large?: boolean;
}

interface Position {
  top: number;
  left?: number;
  right?: number;
}

/** End is the end of the list that gets the focus when the menu opens. */
type End = "first" | "last";

// Gap is the space between the button and the list, and Edge the space
// between the list and the edge of the window.
const Gap = 4;
const Edge = 8;

/** wanted returns the index of the item that a key moves to, or -1. */
function wanted(key: string, at: number, labels: string[]): number {
  const n = labels.length;
  switch (key) {
    case "ArrowDown":
      return (at + 1) % n;
    case "ArrowUp":
      return at <= 0 ? n - 1 : at - 1;
    case "Home":
      return 0;
    case "End":
      return n - 1;
  }
  if (key.length !== 1 || key === " ") {
    return -1;
  }
  for (let i = 1; i <= n; i++) {
    const next = (at + i) % n;
    if (labels[next].toLowerCase().startsWith(key.toLowerCase())) {
      return next;
    }
  }
  return -1;
}

interface MenuListProps {
  id?: string;
  label: string;
  items: readonly MenuItem[];
  end: End;
  /** host gets the list as its last element. */
  host: Element;
  /** place returns the place of the list for its size. */
  place: (width: number, height: number) => Position | null;
  /** inside tells if a click on an element does not close the list. */
  inside?: (el: Node) => boolean;
  onClose: () => void;
  /** onFocusBack gives the focus back to the element that had it before the menu. */
  onFocusBack: () => void;
}

function MenuList({ id, label, items, end, host, place, inside, onClose, onFocusBack }: MenuListProps) {
  const [pos, setPos] = useState<Position | null>(null);
  const list = useRef<HTMLDivElement>(null);
  const now = useRef({ place, inside, onClose, onFocusBack });
  useLayoutEffect(() => {
    now.current = { place, inside, onClose, onFocusBack };
  });
  const enabled = () => Array.from(list.current?.querySelectorAll<HTMLButtonElement>("button:not(:disabled)") ?? []);

  useLayoutEffect(() => {
    const move = () => {
      const p = now.current.place(list.current?.offsetWidth ?? 0, list.current?.offsetHeight ?? 0);
      if (p) {
        setPos(p);
      }
    };
    move();
    window.addEventListener("resize", move);
    window.addEventListener("scroll", move, true);
    return () => {
      window.removeEventListener("resize", move);
      window.removeEventListener("scroll", move, true);
    };
  }, []);

  useEffect(() => {
    const all = enabled();
    all[end === "last" ? all.length - 1 : 0]?.focus();
    const onDown = (e: MouseEvent) => {
      const el = e.target as Node;
      if (!list.current?.contains(el) && !now.current.inside?.(el)) {
        now.current.onClose();
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        now.current.onClose();
        now.current.onFocusBack();
      }
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey, true);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey, true);
    };
  }, [end]);

  const onListKey = (e: ReactKeyboardEvent) => {
    if (e.key === "Tab") {
      // The browser then moves the focus from the element before the menu.
      onClose();
      onFocusBack();
      return;
    }
    if (e.ctrlKey || e.metaKey || e.altKey) {
      return;
    }
    const all = enabled();
    if (all.length === 0) {
      return;
    }
    const next = wanted(
      e.key,
      all.indexOf(document.activeElement as HTMLButtonElement),
      all.map((b) => b.textContent ?? ""),
    );
    if (next >= 0) {
      e.preventDefault();
      all[next].focus();
    }
  };

  return createPortal(
    <div
      ref={list}
      id={id}
      role="menu"
      aria-label={label}
      className="menu"
      // Before its first place, the list is transparent and not hidden: a
      // hidden item cannot get the focus.
      style={pos ?? { top: 0, right: 0, opacity: 0 }}
      onKeyDown={onListKey}
    >
      {items.map((it) => (
        <button
          key={it.label}
          type="button"
          role="menuitem"
          tabIndex={-1}
          className={it.danger ? "menu-item danger" : "menu-item"}
          disabled={it.disabled}
          title={it.title}
          aria-keyshortcuts={it.keys}
          onClick={() => {
            onClose();
            onFocusBack();
            it.onSelect();
          }}
        >
          {it.label}
          {it.keys ? <span className="menu-keys" data-keys={it.keys.replace("Meta+", "⌘")} /> : null}
        </button>
      ))}
    </div>,
    host,
  );
}

/** hostOf returns the dialog or the main part that has an element. */
function hostOf(el: Element | null): Element {
  return el?.closest('[role="dialog"], main') ?? document.body;
}

export function Menu({ label, ariaLabel, items, disabled, large }: MenuProps) {
  const [open, setOpen] = useState<{ end: End; host: Element } | null>(null);
  const button = useRef<HTMLButtonElement>(null);
  const id = useId();
  const show = (end: End) => setOpen({ end, host: hostOf(button.current) });

  return (
    <>
      <button
        ref={button}
        type="button"
        className={large ? "btn" : "btn small"}
        aria-haspopup="menu"
        aria-expanded={open !== null}
        aria-controls={open ? id : undefined}
        aria-label={ariaLabel}
        disabled={disabled}
        onClick={() => (open ? setOpen(null) : show("first"))}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            show(e.key === "ArrowUp" ? "last" : "first");
          }
        }}
      >
        {label}
      </button>
      {open ? (
        <MenuList
          key={open.end}
          id={id}
          label={ariaLabel ?? label}
          items={items}
          end={open.end}
          host={open.host}
          inside={(el) => !!button.current?.contains(el)}
          place={(_, height) => {
            const r = button.current?.getBoundingClientRect();
            if (!r) {
              return null;
            }
            // With no room below the button, the list goes above it.
            const below = r.bottom + Gap;
            const above = r.top - Gap - height;
            const top = below + height > window.innerHeight - Edge && above >= Edge ? above : below;
            return { top, right: Math.max(Edge, window.innerWidth - r.right) };
          }}
          onClose={() => setOpen(null)}
          onFocusBack={() => button.current?.focus()}
        />
      ) : null}
    </>
  );
}

export interface ContextMenuProps {
  label: string;
  items: readonly MenuItem[];
  /** x and y are the place of the right click in the window. */
  x: number;
  y: number;
  /** from is the element that got the right click. */
  from: Element;
  onClose: () => void;
  onFocusBack: () => void;
}

export function ContextMenu({ label, items, x, y, from, onClose, onFocusBack }: ContextMenuProps) {
  return (
    <MenuList
      label={label}
      items={items}
      end="first"
      host={hostOf(from)}
      place={(width, height) => ({
        left: Math.max(Edge, Math.min(x, window.innerWidth - Edge - width)),
        top: Math.max(Edge, Math.min(y, window.innerHeight - Edge - height)),
      })}
      onClose={onClose}
      onFocusBack={onFocusBack}
    />
  );
}
