// <Menu>: the keys of a menu button, and the focus after an action.

import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Menu, type MenuItem } from "./Menu.tsx";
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
