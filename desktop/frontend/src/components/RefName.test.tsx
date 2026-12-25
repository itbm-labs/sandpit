import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { probes } from "../mock/probes.ts";
import { RefName } from "./RefName.tsx";

const doc = document as unknown as { execCommand?: (c: string) => boolean };
afterEach(() => {
  delete doc.execCommand;
  vi.useRealTimers();
});

describe("<RefName>", () => {
  it("shows the name first, the registry under it, and the full reference in the tooltip", () => {
    render(<RefName value="ghcr.io/itbm-labs/sandpit/claude:1.4" />);
    const el = screen.getByTestId("ref-name");
    expect(el.querySelector(".ref-main")?.textContent).toBe("claude:1.4");
    expect(el.querySelector(".ref-place")?.textContent).toBe("ghcr.io/itbm-labs/sandpit");
    expect(el.title).toBe("ghcr.io/itbm-labs/sandpit/claude:1.4");
  });

  it("copies the full reference", () => {
    vi.useFakeTimers();
    const copied: string[] = [];
    doc.execCommand = () => {
      copied.push((document.activeElement as HTMLTextAreaElement).value);
      return true;
    };
    render(<RefName value="ghcr.io/a/b:1" />);
    const button = screen.getByRole("button", { name: "Copy the template reference" });
    button.focus();
    fireEvent.click(button);
    expect(copied).toEqual(["ghcr.io/a/b:1"]);
    expect(button.title).toBe("Copied");
    expect(document.activeElement).toBe(button);
    act(() => void vi.advanceTimersByTime(2000));
    expect(button.title).toBe("Copy the template reference");
  });

  it("shows an empty value and a hostile value as text", () => {
    const { container, rerender } = render(<RefName value="" empty="None" />);
    expect(container.textContent).toBe("None");
    rerender(<RefName value={probes.img} />);
    expect(container.querySelector("img")).toBeNull();
  });
});
