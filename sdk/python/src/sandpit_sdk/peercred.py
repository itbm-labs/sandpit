"""Check the process at the other end of the socket of the local daemon.

The SDK sends nothing to a daemon socket before this check. On Linux, the
check reads SO_PEERCRED. On macOS, it reads LOCAL_PEERCRED and
LOCAL_PEERPID. The process must have the user ID of this process, or be
root. On another system, the check fails, and the SDK does not use the
socket. The rules are the rules of the Go SDK (internal/peercred).
"""

from __future__ import annotations

import os
import socket
import struct
import sys
from dataclasses import dataclass

from .errors import ForeignDaemonError, SDKError

__all__ = ["PeerCred", "check_daemon_peer", "peer_credentials"]

# The values of <sys/un.h> and <sys/ucred.h> on macOS.
_SOL_LOCAL = 0
_LOCAL_PEERCRED = 1
_LOCAL_PEERPID = 2
_XUCRED_VERSION = 0
# struct xucred: u_int cr_version; uid_t cr_uid; short cr_ngroups; gid_t cr_groups[16].
_XUCRED_SIZE = 76
# The value (uid_t)-1: no user.
_NO_ID = 0xFFFFFFFF


@dataclass(frozen=True)
class PeerCred:
    """The identity of the process at the other end of a Unix socket."""

    pid: int
    """The process ID, or 0 when the system does not tell it."""
    uid: int
    """The user ID."""
    gid: int
    """The group ID, or -1 when the system does not tell it."""


def peer_credentials(sock: socket.socket) -> PeerCred:
    """Return the credentials of the peer of a connected Unix socket.

    It raises an OSError, or an SDKError on a system with no peer
    credentials.
    """
    if sys.platform == "linux":
        # struct ucred: pid_t pid; uid_t uid; gid_t gid.
        size = struct.calcsize("=iII")
        raw = sock.getsockopt(socket.SOL_SOCKET, getattr(socket, "SO_PEERCRED", 17), size)
        if len(raw) < size:
            raise SDKError("the peer credentials are too short")
        pid, uid, gid = struct.unpack("=iII", raw[:size])
        if pid == 0 and uid == _NO_ID:
            # Linux gives these values for a socket with no connection.
            raise SDKError("the socket has no peer credentials")
        return PeerCred(pid=pid, uid=uid, gid=gid)
    if sys.platform == "darwin":
        raw = sock.getsockopt(_SOL_LOCAL, _LOCAL_PEERCRED, _XUCRED_SIZE)
        if len(raw) < 12:
            raise SDKError("the peer credentials are too short")
        version, uid, ngroups = struct.unpack("=IIh", raw[:10])
        if version != _XUCRED_VERSION:
            raise SDKError("unknown version of the peer credentials")
        gid = struct.unpack("=I", raw[12:16])[0] if ngroups > 0 and len(raw) >= 16 else -1
        try:
            pid = sock.getsockopt(_SOL_LOCAL, _LOCAL_PEERPID)
        except OSError:
            pid = 0
        return PeerCred(pid=pid, uid=uid, gid=gid)
    raise SDKError("peer credentials are not supported on this OS")


def check_daemon_peer(sock: socket.socket | None, uid: int | None = None) -> None:
    """Check that the peer of sock is the daemon of this user.

    The peer must have the user ID uid (the default is the user of this
    process) or be root. It raises a ForeignDaemonError for a process of
    another user, and an SDKError when the system cannot tell the peer.
    """
    if sock is None:
        raise SDKError("check the owner of the daemon socket: the connection has no socket")
    try:
        cred = peer_credentials(sock)
    except OSError as err:
        raise SDKError(f"check the owner of the daemon socket: {err.strerror or err}") from err
    except SDKError as err:
        raise SDKError(f"check the owner of the daemon socket: {err}") from err
    own = uid if uid is not None else _own_uid()
    if cred.uid not in (own, 0):
        raise ForeignDaemonError(cred.uid, cred.pid)


def _own_uid() -> int:
    getuid = getattr(os, "getuid", None)
    if getuid is None:
        raise SDKError("this system has no user ID")
    uid: int = getuid()
    return uid
