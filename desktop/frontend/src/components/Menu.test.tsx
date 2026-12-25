// <Menu>: the keys of a menu button, and the focus after an action.
// <ContextMenu>: the same list for a right click.

import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { ContextMenu, Menu, type MenuItem } from "./Menu.tsx";
import { Modal } from "./Modal.tsx";

const trigger = () => screen.getByRole("button", { name: "More" });
const focused = () => document.activeElement?.textContent;
const press = (key: string) => fireEvent.keyDown(document.activeElement ?? document.body, { key });

function items(over: Partial<Record<string, MenuItem>> = {}): MenuItem[] {
  return [
    { label: "Changes", onSelect: () => undefined },
    { label: "Not now", onSelect: () => undefined, disabled: true },
    { label: "Network", onSelect: () => undefined },
    over.Remove ?? { label: "Remove…", onSelect: () => undefined, danger: true },
  ];
}

describe("<Menu>", () => {
  it("moves with the arrow keys, Home and End, and leaves out disabled items", () => {
    render(<Menu label="More" items={items()} />);
    fireEvent.click(trigger());
    expect(focused()).toBe("Changes");
    press("ArrowDown");
    expect(focused()).toBe("Network");
    press("ArrowDown");
    expect(focused()).toBe("Remove…");
    press("ArrowDown");
    expect(focused()).toBe("Changes");
    press("ArrowUp");
    expect(focused()).toBe("Remove…");
    press("Home");
    expect(focused()).toBe("Changes");
    press("End");
    expect(focused()).toBe("Remove…");
  });

  it("goes to the next item that starts with the typed letter", () => {
    render(<Menu label="More" items={items()} />);
    fireEvent.click(trigger());
    press("r");
    expect(focused()).toBe("Remove…");
    press("N");
    expect(focused()).toBe("Network");
    press("x");
    expect(focused()).toBe("Network");
  });

  it("opens from the button with the arrow keys", () => {
    render(<Menu label="More" items={items()} />);
    trigger().focus();
    press("ArrowDown");
    expect(focused()).toBe("Changes");
    press("Escape");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger());
    press("ArrowUp");
    expect(focused()).toBe("Remove…");
  });

  it("closes with Tab, and the focus continues from the button", () => {
    render(<Menu label="More" items={items()} />);
    fireEvent.click(trigger());
    expect(press("Tab")).toBe(true);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger());
  });

  it("gives the focus to the button before the action, so that a dialog can give it back", () => {
    const seen = vi.fn();
    function Page() {
      const [ask, setAsk] = useState(false);
      const remove = {
        label: "Remove…",
        onSelect: () => {
          seen(document.activeElement);
          setAsk(true);
        },
      };
      return (
        <>
          <Menu label="More" items={items({ Remove: remove })} />
          {ask ? (
            <Modal title="Remove?" onClose={() => setAsk(false)}>
              <button type="button">Cancel</button>
            </Modal>
          ) : null}
        </>
      );
    }
    render(<Page />);
    fireEvent.click(trigger());
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    expect(seen).toHaveBeenCalledWith(trigger());
    expect(focused()).toBe("Cancel");
    press("Escape");
    expect(document.activeElement).toBe(trigger());
  });

  // A screen reader reads nothing outside a dialog with aria-modal.
  it("is a part of the dialog that has its button, and Escape closes only the menu", () => {
    const onClose = vi.fn();
    render(
      <Modal title="Box" onClose={onClose}>
        <Menu label="More" items={items()} />
      </Modal>,
    );
    fireEvent.click(trigger());
    expect(screen.getByRole("dialog").contains(screen.getByRole("menu"))).toBe(true);
    press("ArrowDown");
    expect(focused()).toBe("Network");
    press("Escape");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(trigger());
  });
});

describe("<ContextMenu>", () => {
  function Page({ onCopy }: { onCopy: () => void }) {
    const [at, setAt] = useState<Element | null>(null);
    return (
      <main>
        <button type="button" onContextMenu={(e) => setAt(e.currentTarget)}>
          Area
        </button>
        {at ? (
          <ContextMenu
            label="Actions"
            items={[{ label: "Copy", onSelect: onCopy, keys: "Meta+C" }, ...items()]}
            x={9000}
            y={-5}
            from={at}
            onClose={() => setAt(null)}
            onFocusBack={() => (at as HTMLElement).focus()}
          />
        ) : null}
      </main>
    );
  }
  const area = () => screen.getByRole("button", { name: "Area" });

  it("shows the list inside the window and in the main part", () => {
    render(<Page onCopy={() => undefined} />);
    fireEvent.contextMenu(area());
    const menu = screen.getByRole("menu", { name: "Actions" });
    expect(screen.getByRole("main").contains(menu)).toBe(true);
    expect(menu.style.left).toBe(`${window.innerWidth - 8}px`);
    expect(menu.style.top).toBe("8px");
    expect(focused()).toBe("Copy");
  });

  // The keys are not a part of the name of the item.
  it("shows the keys of an item", () => {
    render(<Page onCopy={() => undefined} />);
    fireEvent.contextMenu(area());
    const copy = screen.getByRole("menuitem", { name: "Copy" });
    expect(copy.getAttribute("aria-keyshortcuts")).toBe("Meta+C");
    expect(copy.querySelector("[data-keys]")?.getAttribute("data-keys")).toBe("\u2318C");
  });

  it("gives the focus back, and closes with Escape and with a click outside", () => {
    const onCopy = vi.fn();
    render(<Page onCopy={onCopy} />);
    fireEvent.contextMenu(area());
    press("Escape");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(area());
    fireEvent.contextMenu(area());
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();
    fireEvent.contextMenu(area());
    fireEvent.click(screen.getByRole("menuitem", { name: "Copy" }));
    expect(onCopy).toHaveBeenCalledOnce();
    expect(document.activeElement).toBe(area());
  });
});
