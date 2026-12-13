// <Untrusted> and <ErrorNote> show untrusted text as clean text.

import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { probes } from "../mock/probes.ts";
import { ErrorNote } from "./ErrorNote.tsx";
import { Untrusted } from "./Untrusted.tsx";

describe("<Untrusted>", () => {
  it("shows HTML as text", () => {
    const { container } = render(<Untrusted value={probes.img} testId="u" />);
    expect(screen.getByTestId("u").textContent).toBe(probes.img);
    expect(container.querySelector("img")).toBeNull();
  });

  it("shows a frame tag as text", () => {
    const { container } = render(<Untrusted value={probes.iframe} testId="u" />);
    expect(screen.getByTestId("u").textContent).toBe(probes.iframe);
    expect(container.querySelector("iframe")).toBeNull();
  });

  it("isolates the text in a bdi element", () => {
    render(<Untrusted value="name" testId="u" />);
    expect(screen.getByTestId("u").tagName).toBe("BDI");
  });

  it("replaces the bidirectional controls", () => {
    render(<Untrusted value={probes.bidi} testId="u" />);
    const el = screen.getByTestId("u");
    expect(el.textContent).toBe("invoice-\uFFFDfdp.exe");
    expect(el.getAttribute("title")).toBe("invoice-\uFFFDfdp.exe");
  });

  it("replaces the zero-width and control characters", () => {
    render(
      <>
        <Untrusted value={probes.zeroWidth} testId="a" />
        <Untrusted value={"a\u0007b\nc"} testId="b" />
        <Untrusted value={"a\nb\tc"} multiline testId="c" />
      </>,
    );
    expect(screen.getByTestId("a").textContent).toBe("git\uFFFDhub.com");
    expect(screen.getByTestId("b").textContent).toBe("a\uFFFDb\uFFFDc");
    expect(screen.getByTestId("c").textContent).toBe("a\nb\tc");
  });

  it("cuts a long text and keeps the full text in the title", () => {
    const long = "x".repeat(40);
    render(<Untrusted value={long} max={10} testId="u" />);
    const el = screen.getByTestId("u");
    expect(el.textContent).toBe(`${"x".repeat(9)}\u2026`);
    expect(el.getAttribute("title")).toBe(long);
  });

  it("has no title for a short clean text", () => {
    render(<Untrusted value="short" testId="u" />);
    expect(screen.getByTestId("u").hasAttribute("title")).toBe(false);
  });

  it("shows the empty text for a value that is not a string", () => {
    render(
      <>
        <Untrusted value={{ toString: () => "object" }} empty="None" testId="a" />
        <Untrusted value={undefined} testId="b" />
      </>,
    );
    expect(screen.getByTestId("a").textContent).toBe("None");
    expect(screen.getByTestId("a").className).toContain("muted");
    expect(screen.getByTestId("b").textContent).toBe("");
  });
});

describe("<ErrorNote>", () => {
  it("shows nothing without an error", () => {
    const { container } = render(<ErrorNote error={null} />);
    expect(container.textContent).toBe("");
  });

  it("shows the title, the message and the hint as text", () => {
    const { container } = render(
      <ErrorNote error={{ code: "invalid", message: probes.img, hint: probes.bidi }} title="Cannot stop the sandbox" />,
    );
    const note = screen.getByTestId("error-note");
    expect(note.getAttribute("role")).toBe("alert");
    expect(note.dataset.code).toBe("invalid");
    expect(note.textContent).toContain("Cannot stop the sandbox: ");
    expect(note.textContent).toContain(probes.img);
    expect(note.textContent).not.toContain("\u202E");
    expect(container.querySelector("img")).toBeNull();
  });

  it("closes with the Close button", () => {
    const onDismiss = vi.fn();
    render(<ErrorNote error={{ code: "internal", message: "m", hint: "" }} onDismiss={onDismiss} />);
    fireEvent.click(screen.getByRole("button", { name: "Close the error message" }));
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });
});
