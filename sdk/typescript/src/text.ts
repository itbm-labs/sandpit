// This file cleans text from the daemon before the SDK puts it in an error
// message. A remote daemon is not on this computer, and some of its text
// comes from a guest, so the text must not move the cursor or change the
// terminal. The rules are the rules of the Go SDK (pkg/client).

// The characters of the Unicode property Bidi_Control. They change the
// direction of the text on the screen.
const bidiControl = new Set([0x061c, 0x200e, 0x200f, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069]);

// utf8Length returns the number of UTF-8 bytes of a code point.
function utf8Length(cp: number): number {
  if (cp < 0x80) {
    return 1;
  }
  if (cp < 0x800) {
    return 2;
  }
  return cp < 0x10000 ? 3 : 4;
}

// mustReplace tells if a code point becomes a space: a control character,
// a line or paragraph separator, a Bidi_Control character, or half of a
// surrogate pair with no other half.
function mustReplace(cp: number): boolean {
  return (
    cp < 0x20 ||
    (cp >= 0x7f && cp <= 0x9f) ||
    cp === 0x2028 ||
    cp === 0x2029 ||
    (cp >= 0xd800 && cp <= 0xdfff) ||
    bidiControl.has(cp)
  );
}

function clean(s: string, max: number, lines: boolean): string {
  let out = "";
  let size = 0;
  for (let i = 0; i < s.length; ) {
    let cp = s.codePointAt(i) ?? 0x20;
    i += cp > 0xffff ? 2 : 1;
    if (!(lines && (cp === 0x0a || cp === 0x09)) && mustReplace(cp)) {
      cp = 0x20;
    }
    const n = utf8Length(cp);
    if (size + n > max) {
      out += "...";
      break;
    }
    out += String.fromCodePoint(cp);
    size += n;
  }
  return out;
}

// The white space characters of Go's unicode.IsSpace. JavaScript's trim
// also removes U+FEFF, which Go keeps.
const space = "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const trimRe = new RegExp(`^[${space}]+|[${space}]+$`, "g");

/** trimSpace removes the white space at the start and at the end of s, as Go's strings.TrimSpace does. */
export function trimSpace(s: string): string {
  return s.replace(trimRe, "");
}

/**
 * cleanText cleans text from the daemon for one line of a message. Each
 * control character and each character that changes the direction of the
 * text becomes a space. The text stops after `max` UTF-8 bytes with "...".
 * Spaces at the start and at the end go away.
 */
export function cleanText(s: string, max: number): string {
  return trimSpace(clean(s, max, false));
}

/** cleanLines is cleanText that keeps line breaks and tabs. */
export function cleanLines(s: string, max: number): string {
  return trimSpace(clean(s, max, true));
}

// printable matches the characters that Go's strconv.IsPrint accepts:
// letters, marks, numbers, punctuation, symbols and the ASCII space.
const printable = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u;

const quoteEscapes: Record<number, string> = {
  0x07: "\\a",
  0x08: "\\b",
  0x09: "\\t",
  0x0a: "\\n",
  0x0b: "\\v",
  0x0c: "\\f",
  0x0d: "\\r",
  0x22: '\\"',
  0x5c: "\\\\",
};

/**
 * goQuote quotes s as Go's %q verb does, so that the SDK and the Go SDK
 * give the same message. A character that is not printable becomes an
 * escape, for example \x00 or \u202e.
 */
export function goQuote(s: string): string {
  let out = '"';
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0;
    const esc = quoteEscapes[cp];
    if (esc !== undefined) {
      out += esc;
    } else if (cp < 0x80) {
      out += cp >= 0x20 && cp < 0x7f ? ch : "\\x" + cp.toString(16).padStart(2, "0");
    } else if (printable.test(ch)) {
      out += ch;
    } else if (cp < 0x10000) {
      out += "\\u" + cp.toString(16).padStart(4, "0");
    } else {
      out += "\\U" + cp.toString(16).padStart(8, "0");
    }
  }
  return out + '"';
}
