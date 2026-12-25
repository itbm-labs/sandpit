// The keys of the shortcuts, on each platform and in other keyboard layouts.

import { afterEach, describe, expect, it } from "vitest";
import { keyText, leaveKeys, ownsKeys, type Shortcut, shortcutHelp, shortcutOf, terminalHelp } from "./shortcuts.ts";
import { terminalAction } from "./terminal.ts";

/** press sends a key to an element and returns the shortcut that it asks for. */
function press(init: KeyboardEventInit, target: Element = document.body, mac = false): Shortcut | null {
  let got: Shortcut | null = null;
  const on = (e: Event) => {
    got = shortcutOf(e as KeyboardEvent, mac);
  };
  document.addEventListener("keydown", on, { once: true });
  target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init }));
  document.removeEventListener("keydown", on);
  return got;
}

/** add puts a new element with attributes into the page. */
function add(tag: string, attrs: Record<string, string> = {}, parent: Element = document.body): Element {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, v);
  }
  parent.append(el);
  return el;
}

describe("shortcutOf", () => {
  afterEach(() => {
    document.body.replaceChildren();
  });

  it("knows the shortcuts", () => {
    expect(press({ key: "k", ctrlKey: true })).toEqual({ do: "palette" });
    expect(press({ key: "K", ctrlKey: true })).toEqual({ do: "palette" });
    expect(press({ key: "n", ctrlKey: true })).toEqual({ do: "new" });
    expect(press({ key: ",", ctrlKey: true })).toEqual({ do: "settings" });
    expect(press({ key: "1", code: "Digit1", ctrlKey: true })).toEqual({ do: "screen", screen: 1 });
    expect(press({ key: "6", code: "Numpad6", ctrlKey: true })).toEqual({ do: "screen", screen: 6 });
    expect(press({ key: "8", code: "Digit8", ctrlKey: true })).toEqual({ do: "screen", screen: 8 });
    expect(press({ key: "9", code: "Digit9", ctrlKey: true })).toBeNull();
    expect(press({ key: "/" })).toEqual({ do: "filter" });
    expect(press({ key: "?", shiftKey: true })).toEqual({ do: "help" });
    expect(press({ key: "k" })).toBeNull();
    expect(press({ key: "Control", ctrlKey: true })).toBeNull();
  });

  it("uses Cmd on macOS, and leaves Ctrl to the text fields", () => {
    expect(press({ key: "k", metaKey: true }, document.body, true)).toEqual({ do: "palette" });
    expect(press({ key: "k", ctrlKey: true }, document.body, true)).toBeNull();
    expect(press({ key: "k", metaKey: true })).toBeNull();
  });

  it("works in other keyboard layouts", () => {
    // Russian: the key N types т. French: the key 1 types &.
    expect(press({ key: "т", code: "KeyN", ctrlKey: true })).toEqual({ do: "new" });
    expect(press({ key: "&", code: "Digit1", ctrlKey: true })).toEqual({ do: "screen", screen: 1 });
    // Dvorak: the place of K types t. The letter decides.
    expect(press({ key: "t", code: "KeyK", ctrlKey: true })).toBeNull();
    // German: / is Shift+7.
    expect(press({ key: "/", code: "Digit7", shiftKey: true })).toEqual({ do: "filter" });
    // AltGr is Ctrl+Alt on Windows.
    expect(press({ key: "1", code: "Digit1", ctrlKey: true, altKey: true })).toBeNull();
  });

  it("never takes a key from a terminal or a display", () => {
    const term = add("textarea", {}, add("div", {}, add("div", { "data-own-keys": "" })));
    expect(ownsKeys(term)).toBe(true);
    for (const init of [{ key: "k", ctrlKey: true }, { key: "n", ctrlKey: true }, { key: "1", code: "Digit1", ctrlKey: true }, { key: "/" }, { key: "?" }]) {
      expect(press(init, term)).toBeNull();
    }
    expect(press({ key: "k", metaKey: true }, term, true)).toBeNull();
    expect(ownsKeys(document.body)).toBe(false);
  });

  it("does not take / and ? from a text field", () => {
    for (const el of [add("input"), add("input", { type: "search" }), add("textarea"), add("div", { contenteditable: "" })]) {
      expect(press({ key: "/" }, el)).toBeNull();
      expect(press({ key: "?" }, el)).toBeNull();
      expect(press({ key: "k", ctrlKey: true }, el)).toEqual({ do: "palette" });
    }
    expect(press({ key: "/" }, add("input", { type: "checkbox" }))).toEqual({ do: "filter" });
  });

  it("ignores a key that another part used, and a key that repeats", () => {
    const el = add("button");
    el.addEventListener("keydown", (e) => e.preventDefault());
    expect(press({ key: "k", ctrlKey: true }, el)).toBeNull();
    expect(press({ key: "k", ctrlKey: true, repeat: true })).toBeNull();
    expect(press({ key: "/", isComposing: true })).toBeNull();
  });

  it("writes the keys", () => {
    expect(keyText(["Ctrl", "K"], false)).toBe("Ctrl+K");
    expect(keyText(["⌘", "K"], true)).toBe("⌘K");
    expect(shortcutHelp(false)[0]).toEqual({ keys: ["Ctrl", "K"], label: "Find a sandbox, a screen or an action" });
  });

  it("lists the keys that a terminal takes", () => {
    for (const mac of [false, true]) {
      const got = terminalHelp(mac).map(({ keys, label }) => {
        const init = {
          key: keys[keys.length - 1],
          ctrlKey: keys.includes("Ctrl"),
          metaKey: keys.includes("⌘"),
          shiftKey: keys.includes("Shift") || keys.includes("⇧"),
        };
        return [label.split(" ").slice(0, 2).join(" "), terminalAction(new KeyboardEvent("keydown", init), mac)];
      });
      // The page of the app pastes by itself: the terminal gets the text.
      expect(got).toEqual([
        ["Move the", "leave"],
        ["Copy the", "copy"],
        ["Paste a", null],
        ["Find a", "find"],
        ["Make the", "larger"],
        ["Make the", "smaller"],
        ["Set the", "normal"],
      ]);
    }
    expect(keyText(leaveKeys(false), false)).toBe("Ctrl+Shift+M");
    expect(keyText(leaveKeys(true), true)).toBe("⇧⌘M");
  });
});
