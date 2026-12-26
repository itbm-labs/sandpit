// <PathText> shows a path from the daemon in a cell of a table. The last
// part of a path tells two folders apart, so a narrow cell cuts the start of
// the path and keeps the last part. The title has the full path.

import type { CSSProperties } from "react";
import { splitPath } from "../lib/format.ts";
import { cleanText, Limits } from "../lib/text.ts";
import { Untrusted } from "./Untrusted.tsx";

export interface PathTextProps {
  /** value is the path. A value that is not a string shows as empty. */
  value: unknown;
  /** empty is the text to show when the value is empty. */
  empty?: string;
}

/** wide finds the characters that are two columns wide in a font with one width. */
const wide = /[\p{sc=Han}\p{sc=Hiragana}\p{sc=Katakana}\p{sc=Hangul}\p{Extended_Pictographic}]/gu;

/** columns returns the width of a text in characters. */
function columns(text: string): number {
  return [...text].length + (text.match(wide)?.length ?? 0);
}

export function PathText({ value, empty }: PathTextProps) {
  const path = cleanText(value, Limits.path);
  const [head, tail] = splitPath(path);
  return (
    <span className="cell-clip path mono" title={path || undefined} style={{ "--tail": columns(tail) } as CSSProperties}>
      {head ? <Untrusted value={head} max={Limits.path} className="path-head" /> : null}
      <Untrusted value={tail} max={Limits.path} empty={empty} className="path-tail" />
    </span>
  );
}
