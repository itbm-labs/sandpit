import { act, render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Ago } from "./Ago.tsx";

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-01T10:00:00Z"));
});
afterEach(() => vi.useRealTimers());

const pass = (ms: number) => act(() => void vi.advanceTimersByTime(ms));

describe("<Ago>", () => {
  // The text of a build stayed at "0 s" until the next event of the build.
  it("counts on with no other change of the page", () => {
    const { container } = render(<Ago value="2026-12-01T10:00:00Z" />);
    expect(container.textContent).toBe("0 s ago");
    pass(5000);
    expect(container.textContent).toBe("5 s ago");
    pass(60_000);
    expect(container.textContent).toBe("1 min ago");
    pass(120_000);
    expect(container.textContent).toBe("3 min ago");
  });

  it("takes a new time and a time that is not valid", () => {
    const view = render(<Ago value="2026-12-01T09:00:00Z" />);
    expect(view.container.textContent).toBe("1 h ago");
    pass(30_000);
    view.rerender(<Ago value="2026-12-01T10:00:29Z" />);
    pass(1000);
    expect(view.container.textContent).toBe("2 s ago");
    view.rerender(<Ago value="no" empty="Never" />);
    expect(view.container.textContent).toBe("Never");
    view.rerender(<Ago value={null} />);
    expect(view.container.textContent).toBe("-");
  });
});
