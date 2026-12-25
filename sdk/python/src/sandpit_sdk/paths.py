"""Find the socket of the local daemon, with the rules of the Go package internal/paths.

On Linux and macOS, the socket is sandpitd.sock in the runtime folder:
$SANDPIT_RUNTIME_DIR, else $XDG_RUNTIME_DIR/sandpit, else
/run/user/<uid>/sandpit when /run/user/<uid> is a folder of the user, else
~/.sandpit/run on macOS (if the socket paths are not too long), else
$TMPDIR/sandpit-<uid> (/tmp/sandpit-<uid> with no TMPDIR).

On Windows, the socket is the named pipe of pipe_name for the user and the
runtime folder: $SANDPIT_RUNTIME_DIR, else %LOCALAPPDATA%\\sandpit\\run (or
%LOCALAPPDATA%\\sp when that path is too long).
"""

from __future__ import annotations

import hashlib
import os
import posixpath
import stat
import sys
from collections.abc import Mapping
from dataclasses import dataclass, field

from .errors import SDKError, UnsafeDirError
from .host import PIPE_PREFIX

__all__ = [
    "PathEnv",
    "check_runtime_dir",
    "current_user_sid",
    "default_socket",
    "go_to_lower",
    "mac_runtime_dir",
    "pipe_name",
    "runtime_dir",
    "windows_clean",
    "windows_runtime_dir",
]


@dataclass(frozen=True)
class PathEnv:
    """The environment that the functions of this module read.

    A value that is None comes from this process.
    """

    platform: str | None = None
    """The platform, for example "linux" or "win32". The default is sys.platform."""
    env: Mapping[str, str] | None = field(default=None, repr=False)
    """The environment variables. The default is os.environ."""
    uid: int | None = None
    """The user ID on Linux and macOS. The default is os.getuid()."""
    sid: str | None = None
    """The user SID on Windows. The default comes from the access token of this process."""

    def _platform(self) -> str:
        return self.platform if self.platform is not None else sys.platform

    def _env(self) -> Mapping[str, str]:
        return self.env if self.env is not None else os.environ

    def _uid(self) -> int:
        if self.uid is not None:
            return self.uid
        getuid = getattr(os, "getuid", None)
        if getuid is None:
            raise SDKError("this system has no user ID")
        uid: int = getuid()
        return uid


def pipe_name(sid: str, runtime_dir: str) -> str:
    """Return the named pipe of the daemon API on Windows.

    The pipe is for the user with the SID sid and the runtime folder
    runtime_dir::

        \\\\.\\pipe\\sandpitd-<sid>-<the first 8 hex digits of SHA-256(runtime folder)>

    The runtime folder goes into the hash in lower case, after the
    clean-up of windows_clean. This is PipeName of the Go package
    internal/paths.
    """
    data = go_to_lower(windows_clean(runtime_dir)).encode("utf-8", "surrogatepass")
    return f"{PIPE_PREFIX}sandpitd-{sid}-{hashlib.sha256(data).hexdigest()[:8]}"


def go_to_lower(s: str) -> str:
    """Change text to lower case as Go's strings.ToLower does.

    It changes one character at a time, with the simple case mapping of
    Unicode.
    """
    out: list[str] = []
    for ch in s:
        if ch == "\u0130":
            # The full mapping of Python gives "i" and U+0307.
            out.append("i")
            continue
        low = ch.lower()
        # A full mapping with more than one character is not the simple
        # mapping: keep the character.
        out.append(low if len(low) == 1 else ch)
    return "".join(out)


# The length limits of the runtime folder on Windows, as in the Go package
# internal/paths. An AF_UNIX socket path on Windows has at most 107 bytes,
# and the sockets of a sandbox need room after the runtime folder: \sb\, a
# sandbox ID of 12 hex digits, \ and a name of up to 24 bytes.
_MAX_WINDOWS_SOCKET_PATH = 107
_SANDBOX_SOCKET_ROOM = len("\\sb\\") + 12 + 1 + 24


def windows_runtime_dir(local: str) -> str:
    """Return the default runtime folder on Windows.

    local is the local application data folder (%LOCALAPPDATA%). The
    folder is local\\sandpit\\run, or the shorter local\\sp when the sockets
    of a sandbox in local\\sandpit\\run would be too long.
    """
    base = local.rstrip("\\/")
    run = base + "\\sandpit\\run"
    if len(run.encode("utf-8", "surrogatepass")) + _SANDBOX_SOCKET_ROOM <= _MAX_WINDOWS_SOCKET_PATH:
        return run
    return base + "\\sp"


# The largest length of a Unix socket path on macOS.
_MAX_MAC_SOCKET_PATH = 103


def mac_runtime_dir(home: str) -> str:
    """Return the default runtime folder on macOS for the home folder home.

    The folder is home/.sandpit/run. The function returns "" when home is
    empty, or when the sockets of a sandbox in the folder would be too long.
    """
    if not home:
        return ""
    d = posixpath.join(home, ".sandpit", "run")
    if len(d.encode("utf-8", "surrogateescape")) + _SANDBOX_SOCKET_ROOM > _MAX_MAC_SOCKET_PATH:
        return ""
    return d


def runtime_dir(o: PathEnv | None = None) -> str:
    """Return the runtime folder of the local daemon.

    It does not check the folder: see check_runtime_dir.
    """
    o = o or PathEnv()
    env = o._env()
    override = env.get("SANDPIT_RUNTIME_DIR", "")
    if override:
        return override
    if o._platform() == "win32":
        local = env.get("LOCALAPPDATA", "")
        if not _windows_is_abs(local):
            raise SDKError(
                "find the local application data folder (%LOCALAPPDATA%): it is not set; set SANDPIT_RUNTIME_DIR"
            )
        return windows_runtime_dir(local)
    xdg = env.get("XDG_RUNTIME_DIR", "")
    if xdg:
        return posixpath.join(xdg, "sandpit")
    uid = o._uid()
    login = _login_runtime_dir(uid)
    if login:
        return posixpath.join(login, "sandpit")
    if o._platform() == "darwin":
        mac = mac_runtime_dir(env.get("HOME", ""))
        if mac:
            return mac
    return posixpath.join(env.get("TMPDIR", "") or "/tmp", f"sandpit-{uid}")


def default_socket(o: PathEnv | None = None) -> str:
    """Return the socket of the local daemon.

    The socket is sandpitd.sock in the runtime folder, or the named pipe of
    pipe_name on Windows.
    """
    o = o or PathEnv()
    d = runtime_dir(o)
    if o._platform() == "win32":
        return pipe_name(o.sid if o.sid is not None else current_user_sid(), d)
    return posixpath.join(d, "sandpitd.sock")


def check_runtime_dir(d: str, o: PathEnv | None = None) -> None:
    """Check the runtime folder of the local daemon.

    The folder must be a folder and not a symbolic link, it must belong to
    this user, and no other user can write to it. A folder that does not
    exist passes: no daemon listens in it. It raises an UnsafeDirError.

    On Windows, the check refuses only a link and a file. The name of the
    named pipe has the SID of the user, and the daemon gives the pipe an
    access list for the user only.
    """
    o = o or PathEnv()
    win = o._platform() == "win32"
    clean = windows_clean(d) if win else _posix_clean(d)
    try:
        st = os.lstat(clean)
    except FileNotFoundError:
        return
    except OSError as err:
        raise SDKError(f"check the runtime folder {clean}: {err.strerror or err}") from err
    hint = f"Remove {clean}, or {_runtime_dir_hint(o)}"
    if stat.S_ISLNK(st.st_mode) or (win and _is_junction(st)):
        raise UnsafeDirError(clean, "is a symbolic link or a junction" if win else "is a symbolic link", hint)
    if not stat.S_ISDIR(st.st_mode):
        raise UnsafeDirError(clean, "is not a folder", hint)
    if win:
        return
    uid = o._uid()
    if st.st_uid != uid:
        raise UnsafeDirError(clean, f"belongs to another user (uid {st.st_uid})", hint)
    if st.st_mode & 0o022:
        raise UnsafeDirError(clean, f"can be changed by other users (mode {st.st_mode & 0o777:04o})", hint)


def _is_junction(st: os.stat_result) -> bool:
    # A junction or another reparse point on Windows.
    attrs = getattr(st, "st_file_attributes", 0)
    return bool(attrs & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0x400))


def _runtime_dir_hint(o: PathEnv) -> str:
    if o._platform() == "win32":
        return (
            "set SANDPIT_RUNTIME_DIR to a folder that only you can write to "
            "(the default is %LOCALAPPDATA%\\sandpit\\run)."
        )
    return (
        "set XDG_RUNTIME_DIR or SANDPIT_RUNTIME_DIR to a folder that only you can write to "
        f"(the daemon of a systemd user service uses /run/user/{o._uid()}/sandpit)."
    )


# The folder of the per-user runtime folders of systemd-logind.
_USER_RUNTIME_BASE = "/run/user"


def _login_runtime_dir(uid: int) -> str:
    # Return /run/user/<uid> when it is a folder of this user that no other
    # user can write to, else "".
    d = f"{_USER_RUNTIME_BASE}/{uid}"
    try:
        st = os.lstat(d)
    except OSError:
        return ""
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != uid or st.st_mode & 0o022:
        return ""
    return d


def _posix_clean(p: str) -> str:
    # Go's filepath.Clean on Linux and macOS.
    if p == "":
        return "."
    n = posixpath.normpath(p)
    # POSIX keeps a path that starts with exactly two slashes; Go does not.
    if n.startswith("//") and not n.startswith("///"):
        n = n[1:]
    return n


def _is_sep(c: str) -> bool:
    return c in ("\\", "/")


def _at(s: str, i: int) -> str:
    return s[i] if 0 <= i < len(s) else ""


def _windows_is_abs(p: str) -> bool:
    # Go's filepath.IsAbs on Windows.
    n = _volume_name_len(p)
    if n == 0:
        return False
    if _is_sep(_at(p, 0)) and _is_sep(_at(p, 1)):
        return True
    rest = p[n:]
    return rest != "" and _is_sep(rest[0])


def _to_upper_ascii(c: str) -> str:
    return c.upper() if "a" <= c <= "z" else c


def _path_has_prefix_fold(s: str, prefix: str) -> bool:
    # Tell if s starts with prefix, with no regard to the case of ASCII
    # letters, and with "\" and "/" as the same character. When s is longer
    # than prefix, the next character of s must be a separator.
    if len(s) < len(prefix):
        return False
    for i, c in enumerate(prefix):
        if _is_sep(c):
            if not _is_sep(s[i]):
                return False
        elif _to_upper_ascii(c) != _to_upper_ascii(s[i]):
            return False
    return not (len(s) > len(prefix) and not _is_sep(s[len(prefix)]))


def _unc_len(p: str, prefix_len: int) -> int:
    # Return the length of the volume part of a UNC path. prefix_len is the
    # length of the part before the UNC host.
    count = 0
    for i in range(prefix_len, len(p)):
        if _is_sep(p[i]):
            count += 1
            if count == 2:
                return i
    return len(p)


def _cut_path(p: str) -> tuple[str, str, bool]:
    for i, c in enumerate(p):
        if _is_sep(c):
            return p[:i], p[i + 1 :], True
    return p, "", False


def _valid_volume_name_len(p: str, n: int) -> int:
    rest = p[:n]
    while rest != "":
        part, rest, _ = _cut_path(rest)
        if part == "..":
            return 0
    return n


def _volume_name_len(p: str) -> int:
    # Return the length of the volume name at the start of a Windows path,
    # as Go's path/filepath does.
    if len(p) >= 2 and p[1] == ":":
        return 2
    if len(p) == 0 or not _is_sep(p[0]):
        return 0
    if _path_has_prefix_fold(p, "\\\\.") or _path_has_prefix_fold(p, "\\\\?") or _path_has_prefix_fold(p, "\\??"):
        if len(p) == 3:
            return 3
        if _path_has_prefix_fold(p[4:], "UNC"):
            return _valid_volume_name_len(p, _unc_len(p, len("\\\\.\\UNC\\")))
        _, rest, ok = _cut_path(p[4:])
        if not ok:
            return _valid_volume_name_len(p, len(p))
        return _valid_volume_name_len(p, len(p) - len(rest) - 1)
    if len(p) >= 2 and _is_sep(p[1]):
        return _valid_volume_name_len(p, _unc_len(p, 2))
    return 0


class _LazyBuf:
    # The lazybuf of Go's path/filepath: it makes a buffer only when the
    # output is no longer a prefix of the input. The clean-up after Clean
    # (post_clean) depends on that.

    def __init__(self, path: str, vol_and_path: str, vol_len: int) -> None:
        self.path = path
        self.vol_and_path = vol_and_path
        self.vol_len = vol_len
        self.buf: list[str] | None = None
        self.w = 0

    def index(self, i: int) -> str:
        return self.buf[i] if self.buf is not None else self.path[i]

    def append(self, c: str) -> None:
        if self.buf is None:
            if self.w < len(self.path) and self.path[self.w] == c:
                self.w += 1
                return
            self.buf = list(self.path[: self.w]) + ["\0"] * (len(self.path) - self.w)
        self.buf[self.w] = c
        self.w += 1

    def prepend(self, *prefix: str) -> None:
        self.buf = [*prefix, *(self.buf or [])]
        self.w += len(prefix)

    def string(self) -> str:
        if self.buf is None:
            return self.vol_and_path[: self.vol_len + self.w]
        return self.vol_and_path[: self.vol_len] + "".join(self.buf[: self.w])


def windows_clean(text: str) -> str:
    """Return the result of Go's filepath.Clean on Windows.

    It works on any system, so the tests of the pipe name run on Linux too.
    """
    vol_len = _volume_name_len(text)
    p = text[vol_len:]
    if p == "":
        if vol_len > 1 and _is_sep(text[0]) and _is_sep(text[1]):
            return text.replace("/", "\\")
        return text + "."
    rooted = _is_sep(p[0])
    n = len(p)
    out = _LazyBuf(p, text, vol_len)
    r = 0
    dotdot = 0
    if rooted:
        out.append("\\")
        r = 1
        dotdot = 1
    while r < n:
        if _is_sep(p[r]) or (p[r] == "." and (r + 1 == n or _is_sep(p[r + 1]))):
            r += 1
        elif p[r] == "." and _at(p, r + 1) == "." and (r + 2 == n or _is_sep(p[r + 2])):
            r += 2
            if out.w > dotdot:
                out.w -= 1
                while out.w > dotdot and not _is_sep(out.index(out.w)):
                    out.w -= 1
            elif not rooted:
                if out.w > 0:
                    out.append("\\")
                out.append(".")
                out.append(".")
                dotdot = out.w
        else:
            if (rooted and out.w != 1) or (not rooted and out.w != 0):
                out.append("\\")
            while r < n and not _is_sep(p[r]):
                out.append(p[r])
                r += 1
    if out.w == 0:
        out.append(".")
    _post_clean(out)
    return out.string().replace("/", "\\")


def _post_clean(out: _LazyBuf) -> None:
    # Keep Clean from making a relative path absolute or rooted.
    if out.vol_len != 0 or out.buf is None:
        return
    for c in out.buf:
        if _is_sep(c):
            break
        if c == ":":
            out.prepend(".", "\\")
            return
    if len(out.buf) >= 3 and _is_sep(out.buf[0]) and out.buf[1] == "?" and out.buf[2] == "?":
        out.prepend("\\", ".")


def current_user_sid() -> str:
    """Return the SID of the user of this process on Windows.

    It reads the access token of this process. When the SID cannot be
    read, it returns "unknown", as the Go SDK does: no daemon listens on
    that pipe name.
    """
    if sys.platform != "win32":
        return "unknown"
    from . import _winsec

    try:
        return _winsec.current_user_sid()
    except OSError:
        return "unknown"
