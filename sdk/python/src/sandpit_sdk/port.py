"""A byte stream to a TCP port of a sandbox.

Client.dial_port opens the port WebSocket of the API: GET
/v1/sandboxes/{id}/guest-ports/{port}/connect. The daemon connects to the
port on the loopback address of the sandbox and relays the bytes. It opens
no port on its host. The bytes come from the sandbox: they are untrusted.

Each direction ends on its own, as with TCP. send_eof tells the server in
the sandbox that no more data comes, and recv still gives its answer. In
the WebSocket, an empty binary message carries this end.

PortConnection is a socket-like object. AsyncPortConnection is an anyio byte
stream.
"""

from __future__ import annotations

from typing import ClassVar, Final

import anyio

from ._ws import AsyncWebSocket, SyncWebSocket
from .errors import RequestError, SDKError
from .ssh import AsyncSSHConnection, SSHConnection

__all__ = ["MAX_PORT_MESSAGE", "AsyncPortConnection", "PortConnection"]

MAX_PORT_MESSAGE: Final = 1 << 20
"""The largest WebSocket message of the port stream, in bytes (1 MiB), as the daemon reads it."""

_RESET_TEXT = "the connection to the port of the sandbox was reset"
_EOF_TEXT = "send_eof ended the data of the port connection"


class PortConnection(SSHConnection):
    """A sync byte stream to a TCP port of a sandbox (see Client.dial_port).

    It has the socket methods recv, send, sendall, settimeout, gettimeout
    and close, and send_eof. A recv that waits longer than the timeout
    raises TimeoutError (socket.timeout). recv returns b"" at the end of the
    data of the server. A connection that ends before that raises an
    SDKError.
    """

    _closed_text: ClassVar[str] = "the port connection is closed"
    _thread_name: ClassVar[str] = "sandpit-port-read"

    def __init__(self, ws: SyncWebSocket) -> None:
        self._eof_sent = False
        super().__init__(ws)

    def _next(self) -> bytes | SDKError | None:
        try:
            item = self._ws.recv()
        except SDKError as err:
            return err
        if item is None and not self._ws.closed:
            return RequestError(_RESET_TEXT)
        return item or None

    def _finish(self) -> None:
        # The WebSocket answers the pings and the close frame of the daemon
        # only while something reads it.
        try:
            while self._ws.recv() is not None:
                pass
        except SDKError:
            pass

    def sendall(self, data: bytes) -> None:
        """Send all the bytes of data."""
        if self._eof_sent:
            raise RequestError(_EOF_TEXT)
        super().sendall(data)

    def send_eof(self) -> None:
        """Tell the server that no more data comes. recv still gives the data of the server."""
        if self._ws.closed:
            raise RequestError(self._closed_text)
        if not self._eof_sent:
            self._eof_sent = True
            self._ws.send(b"")


class AsyncPortConnection(AsyncSSHConnection):
    """An async byte stream to a TCP port of a sandbox (see AsyncClient.dial_port).

    receive raises anyio.EndOfStream at the end of the data of the server,
    and an SDKError for a connection that ends before that.
    """

    def __init__(self, ws: AsyncWebSocket) -> None:
        super().__init__(ws)
        self._eof_sent = False
        self._eof_received = False

    async def receive(self, max_bytes: int = 65536) -> bytes:
        if not self._buf:
            if self._ws.closed:
                raise anyio.ClosedResourceError
            if self._eof_received:
                raise anyio.EndOfStream
            message = await self._ws.recv()
            if message is None:
                if self._ws.closed:
                    raise anyio.ClosedResourceError
                raise RequestError(_RESET_TEXT)
            if not message:
                self._eof_received = True
                raise anyio.EndOfStream
            self._buf = message
        data, self._buf = self._buf[:max_bytes], self._buf[max_bytes:]
        return data

    async def send(self, item: bytes) -> None:
        if self._eof_sent:
            raise RequestError(_EOF_TEXT)
        await super().send(item)

    async def send_eof(self) -> None:
        """Tell the server that no more data comes. receive still gives the data of the server."""
        if self._ws.closed:
            raise anyio.ClosedResourceError
        if not self._eof_sent:
            self._eof_sent = True
            await self._ws.send(b"")
