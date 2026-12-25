// <Modal>: the focus stays in the dialog and goes back to the button that
// opened it, and a click beside the dialog does not lose typed values.

import { act, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { Modal, modalOpen, type ModalProps } from "./Modal.tsx";

const button = (name: string) => screen.getByRole("button", { name });
const backdrop = () => document.querySelector(".backdrop") as HTMLElement;

/** tab presses Tab. It returns false when the dialog moved the focus itself. */
function tab(shift = false): boolean {
  return fireEvent.keyDown(document.activeElement ?? document.body, { key: "Tab", shiftKey: shift });
}

function Example({ onClose, beside }: { onClose?: () => void; beside?: ModalProps["beside"] }) {
  const [open, setOpen] = useState(false);
  const [gone, setGone] = useState(false);
  const [second, setSecond] = useState(false);
  const close = () => {
    onClose?.();
    setOpen(false);
  };
  return (
    <main tabIndex={-1}>
      {gone ? null : (
        <button type="button" onClick={() => setOpen(true)}>
          Open
        </button>
      )}
      <button type="button">Behind</button>
      {open ? (
        <Modal
          title="Example"
          onClose={close}
          beside={beside}
          footer={
            <>
              <button type="button" onClick={close}>
                Cancel
              </button>
              <button type="button" disabled>
                Not now
              </button>
            </>
          }
        >
          <input aria-label="Name" />
          <button type="button" onClick={() => setSecond(true)}>
            More
          </button>
          <button type="button" onClick={() => setGone(true)}>
            Remove the opener
          </button>
        </Modal>
      ) : null}
      {second ? (
        <Modal title="Second" onClose={() => setSecond(false)}>
          <button type="button">Inner</button>
        </Modal>
      ) : null}
    </main>
  );
}

function open(props: { onClose?: () => void; beside?: ModalProps["beside"] } = {}) {
  render(<Example {...props} />);
  button("Open").focus();
  fireEvent.click(button("Open"));
}

describe("<Modal>", () => {
  it("keeps the focus in the dialog when the user presses Tab", () => {
    open();
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
    // From the last button the focus goes to the first field, and back.
    button("Cancel").focus();
    expect(tab()).toBe(false);
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
    expect(tab(true)).toBe(false);
    expect(document.activeElement).toBe(button("Cancel"));
    // Between two elements the browser moves the focus.
    screen.getByLabelText("Name").focus();
    expect(tab()).toBe(true);
  });

  it("brings the focus back when something behind the dialog takes it", () => {
    open();
    button("More").focus();
    act(() => button("Behind").focus());
    expect(document.activeElement).toBe(button("More"));
    // A click on a text of the dialog leaves no focus. Tab then starts in
    // the dialog, not behind it.
    act(() => (document.activeElement as HTMLElement).blur());
    expect(document.activeElement).toBe(document.body);
    expect(tab()).toBe(false);
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
  });

  it("gives the focus back to the element that opened it", () => {
    open();
    expect(modalOpen()).toBe(true);
    fireEvent.keyDown(document.activeElement as Element, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(button("Open"));
    expect(modalOpen()).toBe(false);
  });

  it("gives the focus to the page when the opener is gone", () => {
    open();
    fireEvent.click(button("Remove the opener"));
    fireEvent.click(button("Cancel"));
    expect(document.activeElement).toBe(document.querySelector("main"));
  });

  it("closes only the dialog on top with Escape", () => {
    open();
    button("More").focus();
    fireEvent.click(button("More"));
    expect(document.activeElement).toBe(button("Inner"));
    fireEvent.keyDown(button("Inner"), { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Second" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Example" })).toBeTruthy();
    expect(document.activeElement).toBe(button("More"));
    fireEvent.keyDown(button("More"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("does not close with the Escape that ends an input method", () => {
    open();
    fireEvent.keyDown(screen.getByLabelText("Name"), { key: "Escape", isComposing: true });
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("closes with a click beside it while the user has typed nothing", () => {
    const onClose = vi.fn();
    open({ onClose });
    fireEvent.mouseDown(screen.getByRole("dialog"));
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.mouseDown(backdrop());
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("does not throw away typed values after a click beside it", () => {
    open();
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "blog" } });
    // The click also does not take the focus from the field.
    expect(fireEvent.mouseDown(backdrop())).toBe(false);
    expect((screen.getByLabelText("Name") as HTMLInputElement).value).toBe("blog");
    expect(screen.getByRole("status").textContent).toContain("Press Esc to close it");
    fireEvent.keyDown(screen.getByLabelText("Name"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("stays open after a click beside it when work is in progress", () => {
    open({ beside: "never" });
    fireEvent.mouseDown(backdrop());
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("closes after a click beside it when there is nothing to keep", () => {
    open({ beside: "always" });
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "blog" } });
    fireEvent.mouseDown(backdrop());
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  // jsdom has no layout, so the test gives the sizes.
  it("marks the body while it has more content below", () => {
    let height = 900;
    const sizes = { scrollHeight: () => height, clientHeight: () => 400 };
    for (const [key, get] of Object.entries(sizes)) {
      Object.defineProperty(HTMLElement.prototype, key, { configurable: true, get });
    }
    onTestFinished(() => {
      for (const key of Object.keys(sizes)) {
        Reflect.deleteProperty(HTMLElement.prototype, key);
      }
    });
    const dialog = () => (
      <Modal title="Long" onClose={() => undefined} footer={<button type="button">Create</button>}>
        <input aria-label="Name" />
      </Modal>
    );
    const view = render(dialog());
    const body = document.querySelector<HTMLElement>(".dialog-body")!;
    expect(body.dataset.more).toBe("true");
    body.scrollTop = 500;
    fireEvent.scroll(body);
    expect(body.dataset.more).toBe("false");
    height = 1200;
    view.rerender(dialog());
    expect(body.dataset.more).toBe("true");
  });
});
