import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { probes } from "../mock/probes.ts";
import { closeToastKey, MaxToasts, showError, showToast, ToastTime } from "../lib/toasts.ts";
import { Toasts } from "./Toasts.tsx";

const titles = () => screen.queryAllByTestId("toast").map((t) => t.querySelector(".toast-title")?.textContent);

describe("<Toasts>", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("closes a message after some time, but not an error or a message in use", () => {
    vi.useFakeTimers();
    render(<Toasts />);
    act(() => {
      showToast({ kind: "ok", title: "Ready" });
      showError("Cannot stop", { code: "internal", message: "boom", hint: "Look at the log." });
    });
    expect(titles()).toEqual(["Cannot stop", "Ready"]);
    fireEvent.mouseEnter(screen.getByText("Ready"));
    act(() => vi.advanceTimersByTime(ToastTime * 3));
    expect(titles()).toEqual(["Cannot stop", "Ready"]);
    fireEvent.mouseLeave(screen.getAllByTestId("toast")[1]);
    act(() => vi.advanceTimersByTime(ToastTime + 1));
    expect(titles()).toEqual(["Cannot stop"]);
    expect(screen.getByTestId("toast").textContent).toContain("Look at the log.");
    fireEvent.click(screen.getByRole("button", { name: "Close the message" }));
    expect(titles()).toEqual([]);
  });

  it("runs the action and closes the message", () => {
    const run = vi.fn();
    render(<Toasts />);
    act(() => void showToast({ kind: "ok", title: "Ready", action: { label: "Open", run } }));
    fireEvent.click(within(screen.getByTestId("toast")).getByRole("button", { name: "Open" }));
    expect(run).toHaveBeenCalledTimes(1);
    expect(titles()).toEqual([]);
  });

  it("replaces a message with the same key, and keeps the errors over the limit", () => {
    render(<Toasts />);
    act(() => {
      showToast({ kind: "error", title: "E1" });
      showToast({ kind: "info", title: "A", key: "k" });
      showToast({ kind: "info", title: "B", key: "k" });
      for (let i = 0; i < MaxToasts - 1; i++) {
        showToast({ kind: "error", title: `F${i}` });
      }
    });
    expect(titles()).toEqual(["E1", "F0", "F1", "F2"]);
    act(() => void showToast({ kind: "info", title: "C", key: "c" }));
    expect(titles()).toHaveLength(MaxToasts);
    act(() => closeToastKey("c"));
    expect(titles()).not.toContain("C");
  });

  it("shows untrusted texts as text in the right live region", () => {
    const { container } = render(<Toasts />);
    act(() => {
      showToast({ kind: "error", title: probes.img, message: probes.iframe, hint: probes.bidi });
      showToast({ kind: "ok", title: probes.svg });
    });
    expect(container.querySelector("img, iframe, svg")).toBeNull();
    expect(container.textContent).not.toMatch(/[\u202A-\u202E\u2066-\u2069]/);
    expect(within(screen.getByRole("log", { name: "Errors" })).getAllByTestId("toast")).toHaveLength(1);
    expect(within(screen.getByRole("log", { name: "Messages" })).getAllByTestId("toast")).toHaveLength(1);
  });
});
