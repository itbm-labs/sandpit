// Text from the daemon, the CLI or a guest is untrusted. Host names, paths,
// sandbox names and terminal output can hold control characters, bidi
// controls that change the order of the text on the screen, and very long
// values. cleanText makes such a text safe to show. React shows the result
// as a text node, never as HTML.

/** REPLACEMENT is the character that takes the place of a removed one. */
export const REPLACEMENT = "\uFFFD";

/** ELLIPSIS ends a text that cleanText cut. */
export const ELLIPSIS = "\u2026";

/** Default limits in characters. */
export const Limits = {
  /** A name, an ID, a host or a state. */
  short: 256,
  /** A path or a URL. */
  path: 1024,
  /** A message, an error or a hint. */
  message: 2000,
} as const;

/**
 * MaxScan is the largest number of characters that cleanTextFull reads
 * from a value with a smaller max. It cuts a very long value early, so
 * that a large text from the daemon or a guest costs little memory.
 */
export const MaxScan = 8192;

export interface CleanOptions {
  /** max is the largest number of characters to keep. The default is 256. */
  max?: number;
  /**
   * multiline keeps line feeds and tabs. Without it, they become
   * REPLACEMENT too.
   */
  multiline?: boolean;
}

export interface CleanResult {
  /** text is the cleaned text, cut to max characters. */
  text: string;
  /** full is the cleaned text before the cut, at most MaxScan or max characters. */
  full: string;
  /** cut tells that text is shorter than full. */
  cut: boolean;
  /** replaced tells that cleanText replaced at least one character. */
  replaced: boolean;
}

// isUnsafe tells if a code point must not be shown: a C0 or C1 control,
// DEL, a line or paragraph separator, a bidi control, an invisible
// character that can hide a part of a name, or a lone surrogate.
export function isUnsafe(cp: number, multiline = false): boolean {
  if (multiline && (cp === 0x0a || cp === 0x09)) {
    return false;
  }
  return (
    cp < 0x20 ||
    (cp >= 0x7f && cp < 0xa0) ||
    cp === 0x00ad || // soft hyphen
    cp === 0x061c || // Arabic letter mark
    cp === 0x180e || // Mongolian vowel separator
    (cp >= 0x200b && cp <= 0x200f) || // zero width characters, LRM, RLM
    (cp >= 0x2028 && cp <= 0x202e) || // separators, LRE, RLE, PDF, LRO, RLO
    (cp >= 0x2060 && cp <= 0x206f) || // word joiner, invisible operators, LRI to PDI, deprecated format characters
    cp === 0xfeff || // byte order mark
    (cp >= 0xfff9 && cp <= 0xfffb) || // interlinear annotation characters
    (cp >= 0xe0000 && cp <= 0xe007f) || // tag characters: invisible text
    (cp >= 0xd800 && cp <= 0xdfff) // lone surrogates
  );
}

/**
 * cleanTextFull replaces each unsafe character (see isUnsafe) with U+FFFD
 * and cuts the text to opts.max characters. A cut text ends with an
 * ellipsis. A value that is not a string gives "".
 */
export function cleanTextFull(value: unknown, opts: CleanOptions = {}): CleanResult {
  const max = Math.max(1, Math.floor(opts.max ?? Limits.short));
  const s = typeof value === "string" ? value : "";
  const limit = Math.max(max, MaxScan);
  const chars: string[] = [];
  let replaced = false;
  let more = false;
  // A for...of loop walks code points, so a surrogate pair stays together
  // and a lone surrogate comes as one value.
  for (const ch of s) {
    if (chars.length >= limit) {
      more = true;
      break;
    }
    if (isUnsafe(ch.codePointAt(0) ?? 0, opts.multiline)) {
      chars.push(REPLACEMENT);
      replaced = true;
    } else {
      chars.push(ch);
    }
  }
  const full = chars.join("");
  if (!more && chars.length <= max) {
    return { text: full, full, cut: false, replaced };
  }
  // The ellipsis takes the place of the last kept character, so that the
  // result has at most max characters.
  const text = chars.slice(0, max - 1).join("") + ELLIPSIS;
  return { text, full, cut: true, replaced };
}

/** cleanText returns only the cleaned text of cleanTextFull. */
export function cleanText(value: unknown, opts: CleanOptions | number = {}): string {
  return cleanTextFull(value, typeof opts === "number" ? { max: opts } : opts).text;
}

/**
 * hasUnsafe tells if a text has a character that cleanText replaces. Use it
 * to check a value before the app sends it to the daemon.
 */
export function hasUnsafe(value: string, multiline = false): boolean {
  for (const ch of value) {
    if (isUnsafe(ch.codePointAt(0) ?? 0, multiline)) {
      return true;
    }
  }
  return false;
}
