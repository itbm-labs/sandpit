"""Clean text from the daemon before it goes into an error message.

A remote daemon is not on this computer, and some of its text comes from a
guest. So the text must not move the cursor or change the terminal. The
rules are the rules of the Go SDK (pkg/client).
"""

from __future__ import annotations

import unicodedata

__all__ = ["clean_lines", "clean_text", "go_quote", "trim_space"]

# The characters of the Unicode property Bidi_Control. They change the
# direction of the text on the screen.
_BIDI_CONTROL = frozenset(
    {0x061C, 0x200E, 0x200F, 0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069}
)

# The white space characters of Go's unicode.IsSpace. Python's str.strip
# also removes U+001C to U+001F, which Go keeps.
_SPACE = (
    "\t\n\v\f\r \x85\xa0\u1680"
    "\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a"
    "\u2028\u2029\u202f\u205f\u3000"
)


def _utf8_length(cp: int) -> int:
    if cp < 0x80:
        return 1
    if cp < 0x800:
        return 2
    return 3 if cp < 0x10000 else 4


def _must_replace(cp: int) -> bool:
    # A control character, a line or paragraph separator, a Bidi_Control
    # character, or a surrogate. A surrogate comes from a byte that is not
    # valid UTF-8 (the error handler surrogateescape) or from a JSON escape
    # with no other half.
    return cp < 0x20 or 0x7F <= cp <= 0x9F or cp in (0x2028, 0x2029) or 0xD800 <= cp <= 0xDFFF or cp in _BIDI_CONTROL


def _clean(s: str, limit: int, lines: bool) -> str:
    out: list[str] = []
    size = 0
    for ch in s:
        cp = ord(ch)
        if not (lines and ch in "\n\t") and _must_replace(cp):
            ch = " "
            cp = 0x20
        n = _utf8_length(cp)
        if size + n > limit:
            out.append("...")
            break
        out.append(ch)
        size += n
    return "".join(out)


def trim_space(s: str) -> str:
    """Remove the white space at the start and at the end of s, as Go's strings.TrimSpace does."""
    return s.strip(_SPACE)


def clean_text(s: str, limit: int) -> str:
    """Clean text from the daemon for one line of a message.

    Each control character and each character that changes the direction
    of the text becomes a space. The text stops after ``limit`` UTF-8
    bytes with "...". The spaces at the start and at the end go away.
    """
    return trim_space(_clean(s, limit, False))


def clean_lines(s: str, limit: int) -> str:
    """Clean text as clean_text does, but keep the line breaks and the tabs."""
    return trim_space(_clean(s, limit, True))


_QUOTE_ESCAPES = {
    0x07: "\\a",
    0x08: "\\b",
    0x09: "\\t",
    0x0A: "\\n",
    0x0B: "\\v",
    0x0C: "\\f",
    0x0D: "\\r",
    0x22: '\\"',
    0x5C: "\\\\",
}


def _printable(ch: str) -> bool:
    # Go's strconv.IsPrint: letters, marks, numbers, punctuation, symbols
    # and the ASCII space.
    return ch == " " or unicodedata.category(ch)[0] in "LMNPS"


def go_quote(s: str) -> str:
    """Quote s as Go's %q verb does.

    So the SDK and the Go SDK give the same message. A character that is
    not printable becomes an escape, for example \\x00 or \\u202e. A byte
    that is not valid UTF-8 (from the error handler surrogateescape)
    becomes \\xNN, as in Go.
    """
    out = ['"']
    for ch in s:
        cp = ord(ch)
        esc = _QUOTE_ESCAPES.get(cp)
        if esc is not None:
            out.append(esc)
        elif cp < 0x80:
            out.append(ch if 0x20 <= cp < 0x7F else f"\\x{cp:02x}")
        elif 0xDC80 <= cp <= 0xDCFF:
            out.append(f"\\x{cp - 0xDC00:02x}")
        elif 0xD800 <= cp <= 0xDFFF:
            out.append(f"\\u{cp:04x}")
        elif _printable(ch):
            out.append(ch)
        elif cp < 0x10000:
            out.append(f"\\u{cp:04x}")
        else:
            out.append(f"\\U{cp:08x}")
    out.append('"')
    return "".join(out)
