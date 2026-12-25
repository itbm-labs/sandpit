"""Tests of the errors and of the clean-up of the text from the daemon."""

from __future__ import annotations

import errno
import json

from hypothesis import given, settings
from hypothesis import strategies as st

from sandpit_sdk import (
    Code,
    ForeignDaemonError,
    RequestError,
    SandpitError,
    SDKError,
    UnreachableError,
    clean_lines,
    clean_text,
    code_for_status,
    error_from_answer,
    error_from_operation,
    go_quote,
    is_conflict,
    is_forbidden,
    is_not_found,
    is_not_implemented,
    is_unauthenticated,
    is_unreachable,
    status_for_code,
    trim_space,
)
from sandpit_sdk.errors import error_from_body
from sandpit_sdk.models import Operation

_BIDI = {0x061C, 0x200E, 0x200F, 0x2028, 0x2029, 0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069}


def unsafe_char(s: str, keep: str = "") -> str:
    """Return the first character of s that can change a terminal, or ""."""
    for ch in s:
        if ch in keep:
            continue
        c = ord(ch)
        if c < 0x20 or 0x7F <= c <= 0x9F or 0xD800 <= c <= 0xDFFF or c in _BIDI:
            return ch
    return ""


def test_error_from_answer_cleans_the_text() -> None:
    # This is TestErrorTextIsCleaned of the Go SDK.
    body = json.loads(r'{"code":"invalid_argument","message":"bad\u001b[2Jvalue\nline 2","hint":"try\u202eagain"}')
    e = error_from_answer(400, body)
    assert e.message == "bad [2Jvalue\nline 2"
    assert e.hint == "try again"
    assert str(e) == "bad [2Jvalue\nline 2 (try again)"
    assert e.code == Code.INVALID
    assert e.status == 400

    plain = error_from_answer(502, "\x1b]0;title\x07" + "x" * 300)
    assert "\x1b" not in str(plain)
    assert "\x07" not in str(plain)
    assert plain.code == Code.INTERNAL

    long = error_from_answer(500, {"code": Code.INTERNAL, "message": "y" * 10000})
    assert len(long.message.encode()) <= 4096 + 3


def test_error_from_answer_uses_the_status() -> None:
    e = error_from_answer(404, "")
    assert e.code == Code.NOT_FOUND
    assert str(e) == "the daemon answered HTTP 404: Not Found"
    assert str(error_from_answer(503, {"other": 1})) == 'the daemon answered HTTP 503: {"other":1}'
    assert error_from_answer(409, None).code == Code.CONFLICT
    assert str(error_from_answer(200, None)) == "unexpected answer from the daemon (HTTP 200)"


def test_error_from_answer_keeps_the_reason() -> None:
    e = error_from_answer(403, {"code": "forbidden", "message": "no", "reason": "insufficient_scope\x1b"})
    assert e.reason == "insufficient_scope"
    assert is_forbidden(e)


def test_error_from_body() -> None:
    e = error_from_body(404, b'{"code":"not_found","message":"sandbox \\"x\\" not found"}')
    assert e.code == Code.NOT_FOUND
    assert e.message == 'sandbox "x" not found'
    bad = error_from_body(500, b"\xff\xfe\x1b[31mred")
    assert unsafe_char(str(bad)) == ""
    deep = error_from_body(500, b"[" * 100000)
    assert deep.code == Code.INTERNAL


@settings(max_examples=300, deadline=None)
@given(st.text(max_size=300), st.text(max_size=300))
def test_text_of_the_daemon_never_changes_the_terminal(message: str, hint: str) -> None:
    e = error_from_answer(400, {"code": "x", "message": message or "m", "hint": hint})
    assert unsafe_char(str(e), "\n\t") == ""
    p = error_from_answer(500, message)
    assert unsafe_char(str(p)) == ""


def _op(error: dict[str, str] | None = None) -> Operation:
    d = {"id": "op-1", "kind": "sandbox.create", "state": "failed", "created_at": "2026-01-02T03:04:05Z"}
    if error is not None:
        d["error"] = error  # type: ignore[assignment]
    return Operation.from_dict(d)


def test_error_from_operation() -> None:
    e = error_from_operation(_op({"code": "conflict", "message": "name\x07 in use", "hint": "pick another"}))
    assert e.status == 409
    assert e.code == Code.CONFLICT
    assert e.message == "name  in use"
    assert e.hint == "pick another"
    assert e.operation is not None
    assert e.operation.id == "op-1"
    assert is_conflict(e)


def test_error_from_operation_with_no_error() -> None:
    e = error_from_operation(_op())
    assert e.code == Code.INTERNAL
    assert str(e) == "operation sandbox.create failed"
    assert str(error_from_operation(_op({"code": "internal", "message": ""}))) == "the operation failed"


def test_codes_and_statuses() -> None:
    codes = [v for k, v in vars(Code).items() if k.isupper()]
    assert len(codes) == 9
    for code in codes:
        assert code_for_status(status_for_code(code)) == code
    assert code_for_status(418) == Code.INTERNAL
    assert status_for_code("other") == 500


def test_helpers_for_each_code() -> None:
    def e(code: str) -> SandpitError:
        return SandpitError(status_for_code(code), code, "m")

    assert is_not_found(e(Code.NOT_FOUND))
    assert not is_not_found(e(Code.CONFLICT))
    assert is_not_implemented(e(Code.NOT_IMPLEMENTED))
    assert is_unauthenticated(e(Code.UNAUTHENTICATED))
    assert not is_not_found(ValueError("not_found"))
    assert isinstance(e(Code.INTERNAL), SDKError)


def test_unreachable_text_of_go() -> None:
    cause = FileNotFoundError(errno.ENOENT, "No such file or directory")
    e = UnreachableError("/x.sock", cause)
    assert str(e) == "cannot connect to the Sandpit daemon at /x.sock: the socket does not exist"
    assert is_unreachable(e)
    refused = UnreachableError("/x.sock", ConnectionRefusedError(errno.ECONNREFUSED, "Connection refused"))
    assert str(refused) == "cannot connect to the Sandpit daemon at /x.sock: connection refused"
    assert not is_unreachable(RequestError("x"))


def test_foreign_daemon_text() -> None:
    assert (
        str(ForeignDaemonError(1001, 42))
        == "the process on the socket is another user (uid 1001, PID 42), not your daemon"
    )
    w = ForeignDaemonError(-1, 7, sid="S-1-5-18", reason="has a restricted token")
    assert (
        str(w)
        == "the process at the daemon address has a restricted token (SID S-1-5-18, PID 7), so it is not your daemon"
    )


def test_clean_text_replaces_control_and_direction_characters() -> None:
    assert clean_text("a\x00b\x9bc\u202ed\u2028e", 100) == "a b c d e"
    assert clean_text("  a\tb\n ", 100) == "a b"
    assert clean_lines(" a\tb\nc\r\n ", 100) == "a\tb\nc"
    assert clean_text("\ud800x", 100) == "x"
    # A byte that is not valid UTF-8, from the error handler surrogateescape.
    assert clean_text(b"a\xffb".decode("utf-8", "surrogateescape"), 100) == "a b"


def test_clean_text_stops_after_max_bytes() -> None:
    assert clean_text("abcdef", 3) == "abc..."
    assert clean_text("ééé", 4) == "éé..."
    assert clean_text("abc", 3) == "abc"


@settings(max_examples=1000, deadline=None)
@given(st.text(max_size=400), st.integers(min_value=0, max_value=300))
def test_clean_text_is_safe(s: str, limit: int) -> None:
    out = clean_text(s, limit)
    assert unsafe_char(out) == ""
    assert len(out.encode()) <= limit + 3
    lines = clean_lines(s, limit)
    assert unsafe_char(lines, "\n\t") == ""
    assert len(lines.encode()) <= limit + 3


def test_trim_space_of_go() -> None:
    assert trim_space("\xa0\t x \u3000\n") == "x"
    # Go keeps U+FEFF and U+001C.
    assert trim_space("\ufeffx") == "\ufeffx"
    assert trim_space("\x1cx") == "\x1cx"


def test_go_quote() -> None:
    assert go_quote('a"b\\c') == r'"a\"b\\c"'
    assert go_quote("\x00\x07\t\n\x7f") == r'"\x00\a\t\n\x7f"'
    assert go_quote("é😀") == '"é😀"'
    assert go_quote("\u202e\x85") == r'"\u202e\u0085"'
    assert go_quote("\U000e0001") == r'"\U000e0001"'
    assert go_quote(b"\xff".decode("utf-8", "surrogateescape")) == r'"\xff"'
