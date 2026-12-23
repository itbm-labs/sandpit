"""A byte stream to the display of a sandbox.

Client.dial_display opens the display WebSocket of the API: GET
/v1/sandboxes/{id}/display/connect. A sandbox made with a display has a
virtual X server with a VNC server in the guest. The daemon relays the bytes
of one RFB (VNC) connection (RFC 6143) and does not read them. The guest VNC
server offers the security type None. The bytes come from the sandbox: they
are untrusted.

The guest VNC server asks for no password: the daemon is the only way in,
and the API token or the local socket controls who can connect. A program
that gives the stream to a VNC viewer on the host must keep the viewer port
private, or add its own password, as "sandpit display" does.

DisplayConnection is a socket-like object for a sync RFB client.
AsyncDisplayConnection is an anyio byte stream.
"""

from __future__ import annotations

from typing import ClassVar, Final

from .ssh import AsyncSSHConnection, SSHConnection

__all__ = ["MAX_DISPLAY_MESSAGE", "MAX_DISPLAY_VIEWERS", "AsyncDisplayConnection", "DisplayConnection"]

MAX_DISPLAY_MESSAGE: Final = 1 << 20
"""The largest WebSocket message of the display stream, in bytes (1 MiB), as the daemon reads it."""

MAX_DISPLAY_VIEWERS: Final = 4
"""The largest number of open viewers of one sandbox display. A fifth viewer gives the code too_many_requests."""


class DisplayConnection(SSHConnection):
    """A sync byte stream to the display of a sandbox (see Client.dial_display).

    It has the socket methods recv, send, sendall, settimeout, gettimeout
    and close. A recv that waits longer than the timeout raises
    TimeoutError (socket.timeout). recv returns b"" at the end of the
    stream.
    """

    _closed_text: ClassVar[str] = "the display connection is closed"
    _thread_name: ClassVar[str] = "sandpit-display-read"


class AsyncDisplayConnection(AsyncSSHConnection):
    """An async byte stream to the display of a sandbox (see AsyncClient.dial_display).

    receive raises anyio.EndOfStream at the end of the stream.
    """

    async def send_eof(self) -> None:
        """A WebSocket has no half close: close the stream instead."""
        raise NotImplementedError("the display stream has no half close; use aclose")
