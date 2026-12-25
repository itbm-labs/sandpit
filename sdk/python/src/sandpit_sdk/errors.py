"""The errors of the SDK.

Each error of the SDK is a :class:`SDKError`. An error answer of the daemon
is a :class:`SandpitError`. Use its ``code`` and its ``reason`` in code, not
the message. The texts of an error never have a token, a secret value, a
private key or the body of a request.
"""

from __future__ import annotations

import contextlib
import errno
import http
import json
from typing import TYPE_CHECKING, Any, Final

from .text import clean_lines, clean_text, go_quote, trim_space

if TYPE_CHECKING:
    from ._generated.models.operation import Operation

__all__ = [
    "Code",
    "DetachedError",
    "ForeignDaemonError",
    "HostError",
    "Reason",
    "RequestError",
    "SDKError",
    "SSHError",
    "SandpitError",
    "TLSBundleError",
    "TarStreamError",
    "UnreachableError",
    "UnsafeDirError",
    "UnsafeEntryError",
    "code_for_status",
    "error_from_answer",
    "error_from_body",
    "error_from_operation",
    "is_conflict",
    "is_forbidden",
    "is_not_found",
    "is_not_implemented",
    "is_unauthenticated",
    "is_unreachable",
    "status_for_code",
]


class Code:
    """The error codes of the API (``SandpitError.code``)."""

    INVALID: Final = "invalid_argument"
    """HTTP 400: the request is not valid."""
    UNAUTHENTICATED: Final = "unauthenticated"
    """HTTP 401: the request has no token, or a token that the daemon does not accept."""
    FORBIDDEN: Final = "forbidden"
    """HTTP 403: the request is not allowed. ``SandpitError.reason`` tells why."""
    NOT_FOUND: Final = "not_found"
    """HTTP 404: the object does not exist."""
    CONFLICT: Final = "conflict"
    """HTTP 409: the request conflicts with the state of the object."""
    NOT_IMPLEMENTED: Final = "not_implemented"
    """HTTP 501: this version of the daemon does not have the feature."""
    TOO_MANY_REQUESTS: Final = "too_many_requests"
    """HTTP 429: a limit of the daemon refuses one more connection now, for example a fifth display viewer."""
    UNAVAILABLE: Final = "unavailable"
    """HTTP 503: the daemon cannot do the request now."""
    INTERNAL: Final = "internal"
    """HTTP 500: an internal error of the daemon."""


class Reason:
    """The reasons of the API errors (``SandpitError.reason``)."""

    INSUFFICIENT_SCOPE: Final = "insufficient_scope"
    """With the code forbidden: the scope of the token is too low."""
    ORG_LOCKED: Final = "org_locked"
    """With the code forbidden: the organisation policy locks the change."""
    ORG_POLICY_INVALID: Final = "org_policy_invalid"
    """The organisation policy is not valid or has expired."""
    KIT_INVALID: Final = "kit_invalid"
    """A kit is not valid."""
    KIT_TOO_LARGE: Final = "kit_too_large"
    """A kit is larger than a limit of the daemon."""
    KIT_CAPABILITY_UNSUPPORTED: Final = "kit_capability_unsupported"
    """A kit needs a capability type that the daemon does not support."""
    KIT_APPROVAL_REQUIRED: Final = "kit_approval_required"
    """The kits ask for more than their grant, and the daemon cannot ask for an approval."""
    KIT_CREDENTIAL_MISSING: Final = "kit_credential_missing"
    """A kit needs a credential that has no secret."""
    DISPLAY_OFF: Final = "display_off"
    """With the code conflict: the sandbox has no display. The display is fixed at create."""
    PORT_CLOSED: Final = "port_closed"
    """With the code conflict: no server listens on the port of the sandbox."""
    SENSITIVE_FOLDER: Final = "sensitive_folder"
    """With the code forbidden: the workspace or a mount is the home folder of
    the user, holds it, or has keys or logins. The create needs
    allow_sensitive_folders."""
    AGENT_RUNNING: Final = "agent_running"
    """With the code conflict: the agent session runs already, so it cannot get arguments."""


# The limit of the message and the hint of an API error, in bytes.
_MAX_MESSAGE = 4096

# The limit of the code and the reason of an API error, in bytes.
_MAX_CODE = 64


class SDKError(Exception):
    """The base class of each error of the SDK."""


class SandpitError(SDKError):
    """An error answer of the daemon, or a failed long operation.

    Use ``code`` and ``reason`` in code, not the message. The message and
    the hint come from the daemon, and the SDK removes the control
    characters from them.
    """

    status: int
    """The HTTP status, for example 404."""
    code: str
    """The stable code of the error, one of :class:`Code`."""
    message: str
    """The message of the daemon, with no hint."""
    hint: str
    """A command or an action that can correct the error, or ""."""
    reason: str
    """A stable detail code, one of :class:`Reason`, or ""."""
    operation: Operation | None
    """For a failed long operation (``Client.wait``), the final operation."""

    def __init__(
        self,
        status: int,
        code: str,
        message: str,
        *,
        hint: str = "",
        reason: str = "",
        operation: Operation | None = None,
    ) -> None:
        super().__init__(f"{message} ({hint})" if hint else message)
        self.status = status
        self.code = code
        self.message = message
        self.hint = hint
        self.reason = reason
        self.operation = operation


class UnreachableError(SDKError):
    """The SDK cannot connect to the daemon.

    ``__cause__`` has the error of the connection.
    """

    socket: str
    """The path of the API socket, the name of the named pipe on Windows, or
    the host of a remote daemon, for example "tcp://server:7443"."""

    def __init__(self, socket: str, cause: BaseException | str) -> None:
        super().__init__(f"cannot connect to the Sandpit daemon at {socket}: {_cause_text(cause)}")
        self.socket = socket
        # The transports set __cause__ again from this value: httpcore2
        # raises the errors of a connection again "from None".
        self._cause = cause if isinstance(cause, BaseException) else None


class RequestError(SDKError):
    """A request to the daemon failed after the connection was made.

    For example, the connection broke, a time limit passed, or the answer
    was not valid. ``__cause__`` has the error of the transport, if there
    is one.
    """

    retryable: bool
    """True when the connection broke after the client sent the request.
    A call with an Idempotency-Key can then send the request again."""

    def __init__(self, message: str, *, retryable: bool = False) -> None:
        super().__init__(message)
        self.retryable = retryable


class ForeignDaemonError(SDKError):
    """The process on the socket of the daemon is another user.

    So it is not your daemon. On Windows, it can also be a process of your
    user with less access, for example a jailed process. The SDK sends it
    nothing.
    """

    uid: int
    """The user ID of the process on the socket. It is -1 on Windows."""
    pid: int
    """The process ID of the process on the socket, or 0 when the system does not tell it."""
    sid: str
    """The user SID of the process on Windows. It is "" on other systems."""
    reason: str
    """Why the process is not your daemon on Windows, for example
    "has a restricted token". It is "" on other systems."""

    def __init__(self, uid: int, pid: int, *, sid: str = "", reason: str = "") -> None:
        if sid:
            why = reason or "belongs to another user"
            text = f"the process at the daemon address {why} (SID {sid}, PID {pid}), so it is not your daemon"
        else:
            text = f"the process on the socket is another user (uid {uid}, PID {pid}), not your daemon"
        super().__init__(text)
        self.uid = uid
        self.pid = pid
        self.sid = sid
        self.reason = reason


class UnsafeDirError(SDKError):
    """The runtime folder of the local daemon is not safe to use.

    It is a symbolic link, it belongs to another user, or other users can
    change what is in it.
    """

    dir: str
    """The runtime folder."""
    why: str
    """Why the folder is not safe, for example "is a symbolic link"."""
    hint: str
    """What to do."""

    def __init__(self, dir: str, why: str, hint: str) -> None:
        super().__init__(f"runtime folder {dir} {why}")
        self.dir = dir
        self.why = why
        self.hint = hint


class HostError(SDKError, ValueError):
    """A host value is not valid.

    The message never has the value of an ssh:// or a tcp:// host, because
    it can have a password.
    """

    unknown_scheme: bool
    """True when the host has a scheme that the SDK does not know."""

    def __init__(self, message: str, *, unknown_scheme: bool = False) -> None:
        super().__init__(message)
        self.unknown_scheme = unknown_scheme


# The limit of the stderr line in the message of an SSHError, in bytes.
_MAX_SSH_ERROR_LINE = 300


class SSHError(SDKError):
    """ssh stopped before the daemon answered.

    ssh cannot connect or log in to the server, or "sandpit system
    dial-stdio" failed on the server. An UnreachableError has it as its
    ``__cause__``.
    """

    exit_code: int
    """The exit code of ssh, or -1 when ssh did not exit with a code. ssh
    exits with 255 when it cannot connect or log in."""
    stderr: str
    """The end of the stderr of ssh (at most 64 KiB), with each control
    character other than a line break and a tab changed to a space."""

    def __init__(self, exit_code: int, stderr: str) -> None:
        text = "ssh closed the connection" if exit_code < 0 else f"ssh exited with code {exit_code}"
        line = _last_line(stderr)
        if line:
            text += ": " + clean_text(line, _MAX_SSH_ERROR_LINE)
        super().__init__(text)
        self.exit_code = exit_code
        self.stderr = stderr

    @property
    def hint(self) -> str:
        """Tell what to do for a known problem, or return ""."""
        if "Host key verification failed" in self.stderr:
            return (
                "Connect to the server once with ssh, and check and accept its host key. "
                "Sandpit runs ssh with BatchMode=yes, so ssh cannot ask."
            )
        if "Permission denied" in self.stderr:
            return (
                "Add your SSH key to the SSH agent with ssh-add, or set the key for the server in ~/.ssh/config. "
                "Sandpit runs ssh with BatchMode=yes, so ssh cannot ask for a password."
            )
        if "command not found" in self.stderr or "sandpit: not found" in self.stderr or self.exit_code == 127:
            return (
                "Install Sandpit on the server. Make sure that sandpit is in the PATH of a non-interactive SSH session."
            )
        if "Could not resolve hostname" in self.stderr:
            return "Check the host name, or add the host to ~/.ssh/config."
        return ""


def _last_line(s: str) -> str:
    # Return the last line of s that is not empty, as the Go SDK does.
    s = s.rstrip(" \t\r\n")
    i = s.rfind("\n")
    if i >= 0:
        s = s[i + 1 :]
    return trim_space(s)


class DetachedError(SDKError):
    """The attach ended with the detach keys, or with close.

    The command session keeps running in the sandbox.
    """

    def __init__(self) -> None:
        super().__init__("detached from the session")


class UnsafeEntryError(SDKError):
    """extract_tar refused an entry of a tar stream."""

    name: str
    """The name of the entry in the stream. It comes from the stream, so it
    is untrusted: escape it before you show it."""
    reason: str
    """Why extract_tar refused the entry."""

    def __init__(self, name: str, reason: str) -> None:
        super().__init__(f"refused tar entry {go_quote(name)}: {reason}")
        self.name = name
        self.reason = reason


class TarStreamError(SDKError):
    """extract_tar or Client.stat cannot read a tar stream, or the stream passed a limit.

    ``__cause__`` has the error of the tar reader, if there is one.
    """


class TLSBundleError(SDKError, ValueError):
    """A client bundle (format sandpit-tls-client/1) or a TLS setting is not valid.

    The message never has the private key or the token.
    """


def _has_code(err: BaseException, code: str) -> bool:
    return isinstance(err, SandpitError) and err.code == code


def is_not_found(err: BaseException) -> bool:
    """Tell if err is an API error with the code not_found."""
    return _has_code(err, Code.NOT_FOUND)


def is_conflict(err: BaseException) -> bool:
    """Tell if err is an API error with the code conflict."""
    return _has_code(err, Code.CONFLICT)


def is_not_implemented(err: BaseException) -> bool:
    """Tell if err is an API error with the code not_implemented.

    This version of the daemon does not have the feature.
    """
    return _has_code(err, Code.NOT_IMPLEMENTED)


def is_unauthenticated(err: BaseException) -> bool:
    """Tell if err is an API error with the code unauthenticated (HTTP 401)."""
    return _has_code(err, Code.UNAUTHENTICATED)


def is_forbidden(err: BaseException) -> bool:
    """Tell if err is an API error with the code forbidden (HTTP 403).

    ``SandpitError.reason`` tells why.
    """
    return _has_code(err, Code.FORBIDDEN)


def is_unreachable(err: BaseException) -> bool:
    """Tell if err is an UnreachableError."""
    return isinstance(err, UnreachableError)


# The texts of the Go SDK for the errors of a connection.
_ERRNO_TEXT = {
    errno.ENOENT: "the socket does not exist",
    errno.ECONNREFUSED: "connection refused",
    errno.EACCES: "permission denied",
}


def _cause_text(cause: BaseException | str) -> str:
    if isinstance(cause, str):
        return cause
    if isinstance(cause, OSError) and cause.errno in _ERRNO_TEXT:
        return _ERRNO_TEXT[cause.errno]
    if isinstance(cause, OSError) and cause.strerror:
        return cause.strerror.lower() if cause.strerror[:1].isupper() else cause.strerror
    text = str(cause)
    return text or type(cause).__name__


def code_for_status(status: int) -> str:
    """Return the code of an error answer with no API error body."""
    return {
        400: Code.INVALID,
        401: Code.UNAUTHENTICATED,
        403: Code.FORBIDDEN,
        404: Code.NOT_FOUND,
        409: Code.CONFLICT,
        429: Code.TOO_MANY_REQUESTS,
        501: Code.NOT_IMPLEMENTED,
        503: Code.UNAVAILABLE,
    }.get(status, Code.INTERNAL)


def status_for_code(code: str) -> int:
    """Return the HTTP status of an error code."""
    return {
        Code.INVALID: 400,
        Code.UNAUTHENTICATED: 401,
        Code.FORBIDDEN: 403,
        Code.NOT_FOUND: 404,
        Code.CONFLICT: 409,
        Code.TOO_MANY_REQUESTS: 429,
        Code.NOT_IMPLEMENTED: 501,
        Code.UNAVAILABLE: 503,
    }.get(code, 500)


def _str_field(o: dict[str, Any], name: str) -> str:
    v = o.get(name)
    return v if isinstance(v, str) else ""


def error_from_answer(status: int, body: Any) -> SandpitError:
    """Make a SandpitError from an answer that is not a success.

    body is the JSON value of the body, or its text when it is not JSON.
    """
    if isinstance(body, dict):
        message = _str_field(body, "message")
        if message:
            return SandpitError(
                status,
                clean_text(_str_field(body, "code"), _MAX_CODE),
                clean_lines(message, _MAX_MESSAGE),
                hint=clean_lines(_str_field(body, "hint"), _MAX_MESSAGE),
                reason=clean_text(_str_field(body, "reason"), _MAX_CODE),
            )
    if 200 <= status < 300:
        return SandpitError(status, Code.INTERNAL, f"unexpected answer from the daemon (HTTP {status})")
    text = ""
    if isinstance(body, str):
        text = body
    elif body is not None:
        try:
            text = json.dumps(body, ensure_ascii=False, separators=(",", ":"))
        except (ValueError, TypeError, RecursionError):
            text = ""
    msg = clean_text(text, 200) or _status_text(status)
    return SandpitError(status, code_for_status(status), f"the daemon answered HTTP {status}: {msg}")


def error_from_body(status: int, data: bytes) -> SandpitError:
    """Make a SandpitError from the bytes of an error answer."""
    text = data.decode("utf-8", "surrogateescape")
    body: Any = text
    # A deep JSON value makes json.loads raise RecursionError.
    with contextlib.suppress(ValueError, RecursionError):
        body = json.loads(data)
    return error_from_answer(status, body)


def _status_text(status: int) -> str:
    try:
        return http.HTTPStatus(status).phrase
    except ValueError:
        return ""


def error_from_operation(op: Operation) -> SandpitError:
    """Make a SandpitError from the error of a failed long operation."""
    from ._generated.types import Unset

    e = op.error
    if isinstance(e, Unset):
        kind = clean_text(str(op.kind), _MAX_CODE)
        return SandpitError(500, Code.INTERNAL, f"operation {kind} failed", operation=op)
    code = clean_text(e.code, _MAX_CODE)
    hint = "" if isinstance(e.hint, Unset) else e.hint
    reason = "" if isinstance(e.reason, Unset) else e.reason
    return SandpitError(
        status_for_code(code),
        code,
        clean_lines(e.message, _MAX_MESSAGE) or "the operation failed",
        hint=clean_lines(hint, _MAX_MESSAGE),
        reason=clean_text(reason, _MAX_CODE),
        operation=op,
    )
