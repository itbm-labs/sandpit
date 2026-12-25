import { describe, expect, it } from "vitest";
import { placeText, refParts } from "./ref.ts";

describe("refParts", () => {
  it.each([
    ["ghcr.io/itbm-labs/sandpit/claude:1.4", "claude:1.4", "ghcr.io/itbm-labs/sandpit"],
    ["alpine:3.22", "alpine:3.22", ""],
    ["localhost:5000/team/tool", "tool", "localhost:5000/team"],
    ["localhost:5000/tool:2", "tool:2", "localhost:5000"],
    ["ghcr.io/a/b@sha256:0123456789abcdef0123456789abcdef", "b@0123456789ab", "ghcr.io/a"],
    // The tag says more than the digest.
    ["ghcr.io/a/b:3@sha256:0123456789abcdef", "b:3", "ghcr.io/a"],
    ["", "", ""],
    ["a/", "a/", ""],
    ["/a", "a", ""],
    ["@sha256:12", "@sha256:12", ""],
  ])("cuts %s", (ref, name, place) => {
    expect(refParts(ref)).toEqual({ name, place });
  });

  it("takes any value", () => {
    expect(refParts(null)).toEqual({ name: "", place: "" });
    expect(refParts(7)).toEqual({ name: "", place: "" });
    const chars = "ab:/@.-0 \u0000\u202e";
    for (let i = 0; i < 2000; i++) {
      const s = Array.from({ length: Math.floor(Math.random() * 12) }, () => chars[Math.floor(Math.random() * chars.length)]).join("");
      const p = refParts(s);
      // A reference that is not empty has a name to show.
      expect(p.name === "").toBe(s.trim() === "");
    }
  });
});

it("names the registry of the built-in templates", () => {
  expect(placeText(refParts("sandpit.invalid/claude-code:3f1c9a7be204").place)).toBe("Built on this computer");
  expect(placeText("ghcr.io/a")).toBe("ghcr.io/a");
});
