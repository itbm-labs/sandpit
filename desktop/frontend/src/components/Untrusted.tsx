// <Untrusted> shows a text from the daemon, the CLI or a guest. It cleans
// the text (see cleanText), cuts it, and puts it into a <bdi> element, so
// that the text cannot change the order of the text around it. The full
// cleaned text is in the title. React makes a text node: the text is never
// HTML.

import { cleanTextFull, Limits } from "../lib/text.ts";

export interface UntrustedProps {
  /** value is the text. A value that is not a string shows as empty. */
  value: unknown;
  /** max is the largest number of characters to show. */
  max?: number;
  /** multiline keeps line feeds and tabs. */
  multiline?: boolean;
  /** empty is the text to show when the value is empty. */
  empty?: string;
  className?: string;
  /** testId sets data-testid. */
  testId?: string;
}

export function Untrusted({ value, max = Limits.short, multiline = false, empty = "", className, testId }: UntrustedProps) {
  const r = cleanTextFull(value, { max, multiline });
  const classes = ["untrusted", className, r.text === "" && empty ? "muted" : ""].filter(Boolean).join(" ");
  // The title holds at most Limits.message characters, so a very long
  // value does not make a very long tooltip.
  const title = r.cut || r.replaced ? cleanTextFull(r.full, { max: Limits.message, multiline }).text : undefined;
  return (
    <bdi className={classes} title={title} data-testid={testId} style={multiline ? { whiteSpace: "pre-wrap" } : undefined}>
      {r.text === "" ? empty : r.text}
    </bdi>
  );
}
