import { render, screen, waitFor } from "@testing-library/react";
import { useEffect, useState } from "react";
import { expect, it } from "vitest";

// Late shows a text later, and sets the title of the page in an effect.
// React runs the effect in a task after the text shows.
function Late({ n }: { n: number }) {
  const [text, setText] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setText(`text ${n}`), 1);
    return () => clearTimeout(timer);
  }, [n]);
  useEffect(() => {
    document.title = text;
  }, [text]);
  return <p>{text}</p>;
}

// busy uses the CPU, as other programs do on a computer with a high load.
function busy(ms: number): void {
  const end = performance.now() + ms;
  while (performance.now() < end) {
    // Wait.
  }
}

it("runs the effects of React before waitFor returns", async () => {
  let early = 0;
  for (let n = 0; n < 100; n++) {
    const { unmount } = render(<Late n={n} />);
    await waitFor(() => {
      expect(screen.getByText(`text ${n}`)).toBeTruthy();
      // A timer of zero milliseconds that starts now is due at once.
      queueMicrotask(() => queueMicrotask(() => queueMicrotask(() => queueMicrotask(() => busy(2)))));
    });
    if (document.title !== `text ${n}`) {
      early++;
    }
    unmount();
  }
  expect(early).toBe(0);
});
