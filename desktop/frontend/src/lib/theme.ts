// The colours of the app: light, dark, or the same as the desktop. The
// preference is in the preferences file (PrefsService). The page also keeps
// a copy in its local storage, so that a window has the right colours from
// its first frame, and so that the other windows change at the same time.
//
// The theme is the attribute data-theme of the root element: "light" or
// "dark". components/app.css has the colours of each one.

import { attempt } from "./call.ts";
import { PrefsService } from "./services.ts";

/** Themes are the themes of the preference, with their names in the settings. */
export const Themes = [
  { value: "system", label: "Same as the desktop" },
  { value: "light", label: "Light" },
  { value: "dark", label: "Dark" },
] as const;

export type Theme = (typeof Themes)[number]["value"];

/** ThemeKey is the key of the copy in the local storage. */
export const ThemeKey = "sandpit.theme";

let theme: Theme = "system";
// choices counts the calls of setTheme.
let choices = 0;

/** toTheme returns v when it is a theme, else "system". */
export function toTheme(v: unknown): Theme {
  return Themes.find((t) => t.value === v)?.value ?? "system";
}

function darkQuery(): MediaQueryList | null {
  return typeof window.matchMedia === "function" ? window.matchMedia("(prefers-color-scheme: dark)") : null;
}

function show(): void {
  const dark = theme === "dark" || (theme === "system" && (darkQuery()?.matches ?? false));
  document.documentElement.dataset.theme = dark ? "dark" : "light";
}

/** setTheme changes the colours of all windows of the app. */
export function setTheme(t: Theme): void {
  choices++;
  theme = t;
  show();
  try {
    localStorage.setItem(ThemeKey, t);
  } catch {
    // The page works with no storage.
  }
}

/** currentTheme returns the theme that the page uses. */
export function currentTheme(): Theme {
  return theme;
}

/**
 * startTheme sets the colours from the copy in the storage, then from the
 * preferences, and follows the desktop and the other windows. It returns a
 * function that stops this.
 */
export function startTheme(): () => void {
  try {
    theme = toTheme(localStorage.getItem(ThemeKey));
  } catch {
    theme = "system";
  }
  show();
  const q = darkQuery();
  const onStorage = (e: StorageEvent) => {
    if (e.key === ThemeKey) {
      theme = toTheme(e.newValue);
      show();
    }
  };
  q?.addEventListener("change", show);
  window.addEventListener("storage", onStorage);
  let live = true;
  const before = choices;
  void attempt(PrefsService.Get()).then((r) => {
    // A choice of the user during the load is newer than the answer.
    if (live && r.value && choices === before) {
      setTheme(toTheme(r.value.prefs.theme));
    }
  });
  return () => {
    live = false;
    q?.removeEventListener("change", show);
    window.removeEventListener("storage", onStorage);
  };
}
