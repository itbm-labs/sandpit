// The keyboard shortcuts of the main window. shortcutOf tells what a key
// press asks for; components/Shortcuts.tsx does it.
//
// The shortcuts never take a key from a terminal or a display: these send
// each key to the sandbox. Their elements have the attribute data-own-keys.
// The keys with no Ctrl or Cmd also do nothing while the user types text.

/** Shortcut is an action that a shortcut starts. */
export type Shortcut =
  | { do: "palette" | "new" | "settings" | "filter" | "help" }
  /** screen is the place in the sidebar, from 1. */
  | { do: "screen"; screen: number };

/** Screens is the number of screens that have a shortcut with a digit. The Settings screen has its own shortcut. */
export const Screens = 9;

/** onMac tells if the app runs on macOS, where Cmd takes the place of Ctrl. */
export function onMac(): boolean {
  return typeof navigator !== "undefined" && /^mac/i.test(navigator.platform);
}

/** ShortcutHelp is a line of the list of shortcuts. */
export interface ShortcutHelp {
  /** keys are the keys to press together. */
  keys: string[];
  label: string;
}

/** modKey returns the name of the key that starts most shortcuts. */
export function modKey(mac = onMac()): string {
  return mac ? "⌘" : "Ctrl";
}

/** ariaMod returns the name of the same key for the attribute aria-keyshortcuts. */
export function ariaMod(mac = onMac()): string {
  return mac ? "Meta" : "Control";
}

/** shortcutHelp returns the shortcuts that work on each screen. */
export function shortcutHelp(mac = onMac()): ShortcutHelp[] {
  const mod = modKey(mac);
  return [
    { keys: [mod, "K"], label: "Find a sandbox, a screen or an action" },
    { keys: [mod, "N"], label: "New sandbox" },
    { keys: [mod, `1 to ${Screens}`], label: "Go to a screen of the sidebar" },
    { keys: [mod, ","], label: "Settings" },
    { keys: ["/"], label: "Filter the list of the sandboxes" },
    { keys: ["J"], label: "Changes of a sandbox: the next file" },
    { keys: ["K"], label: "Changes of a sandbox: the file before" },
    { keys: ["V"], label: "Changes of a sandbox: mark the file as viewed, and go to the next one" },
    { keys: ["X"], label: "Changes of a sandbox: select the file" },
    { keys: ["?"], label: "Show this list" },
  ];
}

/** leaveKeys returns the keys that move the focus out of a terminal. */
export function leaveKeys(mac = onMac()): string[] {
  return mac ? ["⇧", "⌘", "M"] : ["Ctrl", "Shift", "M"];
}

/** terminalHelp returns the keys that the app takes in a terminal (terminalAction in terminal.ts). */
export function terminalHelp(mac = onMac()): ShortcutHelp[] {
  const mod = modKey(mac);
  // Ctrl with a letter belongs to the command in the terminal.
  const letters = mac ? [mod] : [mod, "Shift"];
  return [
    { keys: leaveKeys(mac), label: "Move the focus out of the terminal" },
    { keys: [...letters, "C"], label: "Copy the selected text" },
    { keys: [...letters, "V"], label: "Paste a text" },
    { keys: [...letters, "F"], label: "Find a text in the output" },
    { keys: [mod, "+"], label: "Make the text larger" },
    { keys: [mod, "-"], label: "Make the text smaller" },
    { keys: [mod, "0"], label: "Set the size of the text to its default" },
  ];
}

/** keyText returns the keys of a shortcut as text, for example "Ctrl+K". */
export function keyText(keys: readonly string[], mac = onMac()): string {
  return keys.join(mac ? "" : "+");
}

// The text of the key in a layout with other letters, for example Cyrillic,
// is not a Latin letter. The place of the key then decides.
function letter(e: KeyboardEvent): string {
  if (/^[a-z]$/i.test(e.key)) {
    return e.key.toLowerCase();
  }
  return /^[\x20-\x7e]*$/.test(e.key) ? "" : (/^Key([A-Z])$/.exec(e.code)?.[1].toLowerCase() ?? "");
}

// In some layouts, for example the French one, a digit needs the Shift key.
function digit(e: KeyboardEvent): number {
  return Number(/^(?:Digit|Numpad)([1-9])$/.exec(e.code)?.[1] ?? (/^[1-9]$/.test(e.key) ? e.key : 0));
}

const typing = 'input:not([type="checkbox"]):not([type="radio"]):not([type="button"]), textarea, select, [contenteditable]';

/** ownsKeys tells if an element sends each key to a sandbox. */
export function ownsKeys(el: EventTarget | null): boolean {
  return el instanceof Element && el.closest("[data-own-keys], .xterm") !== null;
}

/**
 * plainKey returns the letter of a key press with no Ctrl, Cmd, Alt or
 * Shift, for the keys of one screen. It returns "" while the user types
 * text, and for a key that belongs to a terminal or a display.
 */
export function plainKey(e: KeyboardEvent): string {
  if (e.defaultPrevented || e.isComposing || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey || ownsKeys(e.target)) {
    return "";
  }
  return e.target instanceof Element && e.target.closest(typing) ? "" : letter(e);
}

/** shortcutOf returns the shortcut of a key press, or null. */
export function shortcutOf(e: KeyboardEvent, mac = onMac()): Shortcut | null {
  if (e.defaultPrevented || e.isComposing || e.repeat || ownsKeys(e.target)) {
    return null;
  }
  const mod = mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
  if (mod && !e.altKey) {
    if (e.key === ",") {
      return { do: "settings" };
    }
    if (e.shiftKey) {
      return null;
    }
    switch (letter(e)) {
      case "k":
        return { do: "palette" };
      case "n":
        return { do: "new" };
    }
    const n = digit(e);
    return n >= 1 && n <= Screens ? { do: "screen", screen: n } : null;
  }
  if (e.ctrlKey || e.metaKey || e.altKey || (e.target instanceof Element && e.target.closest(typing))) {
    return null;
  }
  // The Shift key is part of these keys in some layouts.
  if (e.key === "/") {
    return { do: "filter" };
  }
  return e.key === "?" ? { do: "help" } : null;
}
