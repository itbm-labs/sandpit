import { act, renderHook } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { href, matchPath, navigate, pathFor, pathFromHash, useRoutePath } from "./router.ts";

describe("router", () => {
  it("reads the path of a hash", () => {
    expect(pathFromHash("")).toBe("/");
    expect(pathFromHash("#")).toBe("/");
    expect(pathFromHash("#/")).toBe("/");
    expect(pathFromHash("#/sandboxes")).toBe("/sandboxes");
    expect(pathFromHash("#/sandboxes/")).toBe("/sandboxes");
    expect(pathFromHash("#sandboxes")).toBe("/sandboxes");
    expect(pathFromHash("#/sandboxes?x=1")).toBe("/sandboxes");
  });

  it("matches patterns and decodes params", () => {
    expect(matchPath("/sandboxes", "/sandboxes")).toEqual({});
    expect(matchPath("/sandboxes/:id", "/sandboxes/sb-1")).toEqual({ id: "sb-1" });
    expect(matchPath("/sandboxes/:id/:tab", "/sandboxes/a%2Fb/terminal")).toEqual({ id: "a/b", tab: "terminal" });
    expect(matchPath("/sandboxes/:id", "/sandboxes")).toBeNull();
    expect(matchPath("/sandboxes/:id", "/sandboxes/a/b")).toBeNull();
    expect(matchPath("/sandboxes/:id", "/policy/a")).toBeNull();
    expect(matchPath("/sandboxes/:id", "/sandboxes/%E0%A4%A")).toBeNull();
  });

  it("encodes params, so that a value cannot add segments", () => {
    expect(pathFor("/sandboxes/:id/:tab", { id: "a/../b", tab: "terminal" })).toBe("/sandboxes/a%2F..%2Fb/terminal");
    const scheme = ["java", "script"].join("");
    expect(pathFor("/sandboxes/:id", { id: `${scheme}:alert(1)` })).toBe(`/sandboxes/${scheme}%3Aalert(1)`);
    expect(href(pathFor("/sandboxes/:id", { id: "x" }))).toBe("#/sandboxes/x");
    expect(href("policy")).toBe("#/policy");
  });

  it("follows the hash", async () => {
    const { result } = renderHook(() => useRoutePath());
    expect(result.current).toBe("/");
    await act(async () => {
      navigate("/policy");
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(result.current).toBe("/policy");
    act(() => navigate("/secrets", { replace: true }));
    expect(result.current).toBe("/secrets");
  });
});
