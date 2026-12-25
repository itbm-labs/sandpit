import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mockCalls, mockState } from "../mock/index.ts";
import { currentTheme, setTheme, startTheme, ThemeKey, toTheme } from "./theme.ts";

// jsdom has no matchMedia: this one tells what the desktop uses.
function desktop(dark: boolean) {
  const listeners = new Set<() => void>();
  const q = {
    matches: dark,
    addEventListener: (_: string, fn: () => void) => listeners.add(fn),
    removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
  };
  vi.stubGlobal("matchMedia", () => q);
  return {
    change(d: boolean) {
      q.matches = d;
      listeners.forEach((fn) => fn());
    },
    listeners,
  };
}

const shown = () => document.documentElement.dataset.theme;
let stop = () => {};

beforeEach(() => localStorage.clear());
afterEach(() => {
  stop();
  stop = () => {};
  vi.unstubAllGlobals();
  delete document.documentElement.dataset.theme;
});

describe("theme", () => {
  it("takes only the three names", () => {
    expect(["light", "dark", "system", "blue", null, 1].map(toTheme)).toEqual(["light", "dark", "system", "system", "system", "system"]);
  });

  it("follows the desktop, and stops when the user selects a theme", async () => {
    const d = desktop(true);
    stop = startTheme();
    expect(shown()).toBe("dark");
    d.change(false);
    expect(shown()).toBe("light");
    setTheme("dark");
    expect(shown()).toBe("dark");
    d.change(false);
    expect(shown()).toBe("dark");
    expect(localStorage.getItem(ThemeKey)).toBe("dark");
    stop();
    expect(d.listeners.size).toBe(0);
  });

  it("starts with the copy of the last run, then reads the preferences", async () => {
    desktop(false);
    mockState().prefs.theme = "light";
    localStorage.setItem(ThemeKey, "dark");
    stop = startTheme();
    expect(shown()).toBe("dark");
    await vi.waitFor(() => expect(shown()).toBe("light"));
    expect(currentTheme()).toBe("light");
    expect(localStorage.getItem(ThemeKey)).toBe("light");
  });

  it("keeps a choice that the user makes before the preferences are there", async () => {
    desktop(false);
    stop = startTheme();
    setTheme("dark");
    await vi.waitFor(() => expect(mockCalls("PrefsService.Get").length).toBe(1));
    await new Promise((r) => setTimeout(r, 0));
    expect(shown()).toBe("dark");
    expect(localStorage.getItem(ThemeKey)).toBe("dark");
  });

  it("changes with the other windows of the app", async () => {
    desktop(false);
    stop = startTheme();
    await vi.waitFor(() => expect(localStorage.getItem(ThemeKey)).toBe("system"));
    window.dispatchEvent(new StorageEvent("storage", { key: ThemeKey, newValue: "dark" }));
    expect(shown()).toBe("dark");
    window.dispatchEvent(new StorageEvent("storage", { key: "other", newValue: "light" }));
    expect(shown()).toBe("dark");
    window.dispatchEvent(new StorageEvent("storage", { key: ThemeKey, newValue: "<b>" }));
    expect(shown()).toBe("light");
  });
});
