// @vitest-environment node
// The helpers of the calls of the bound methods.

import { describe, expect, it } from "vitest";
import { eachAtOnce } from "./call.ts";

describe("eachAtOnce", () => {
  it("works on some items at the same time, and on each one", async () => {
    let now = 0;
    let most = 0;
    const done: number[] = [];
    await eachAtOnce([1, 2, 3, 4, 5, 6, 7], 3, async (i) => {
      now++;
      most = Math.max(most, now);
      await new Promise((r) => setTimeout(r, 1));
      now--;
      done.push(i);
    });
    expect(most).toBe(3);
    expect(done.sort()).toEqual([1, 2, 3, 4, 5, 6, 7]);
  });

  it("ends at once with no items", async () => {
    await expect(eachAtOnce([], 3, () => Promise.reject(new Error("not called")))).resolves.toBeUndefined();
  });
});
