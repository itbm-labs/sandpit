// copyText puts a text into the clipboard. The app gives a page no access
// to the clipboard, so that no page can read it. A copy of a selected text
// needs no such access.

/** copyText returns false when the browser cannot copy the text. */
export function copyText(text: string): boolean {
  const before = document.activeElement;
  const area = document.createElement("textarea");
  area.value = text;
  area.readOnly = true;
  area.className = "sr-only";
  area.setAttribute("aria-hidden", "true");
  // In a dialog, the focus cannot leave the dialog.
  (before?.closest('[role="dialog"]') ?? document.body).append(area);
  let copied = false;
  try {
    area.focus({ preventScroll: true });
    area.select();
    copied = document.execCommand("copy");
  } catch {
    // The caller tells the user.
  }
  area.remove();
  if (before instanceof HTMLElement) {
    before.focus({ preventScroll: true });
  }
  return copied;
}
