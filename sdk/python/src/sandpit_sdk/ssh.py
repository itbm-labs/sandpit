"""A byte stream to the SSH server of a sandbox.

Client.dial_ssh opens the SSH WebSocket of the API: GET
/v1/sandboxes/{id}/ssh/connect. The daemon relays the bytes to the SSH
server of the sandbox and does not read them. Run an SSH client over the
stream, and check the host key against SSHEndpoint.host_key (see
Client.sandbox_ssh). The bytes come from the sandbox: they are untrusted
until the SSH client has checked the host key.

SSHConnection is a socket-like object for a sync SSH client, for example
paramiko (paramiko.Transport(conn)). AsyncSSHConnection is an anyio byte
stream.
"""

from __future__ import annotations

import queue
import threading
from typing import ClassVar, Final, Self

import anyio
import anyio.abc

from ._ws import AsyncWebSocket, SyncWebSocket
from .errors import RequestError, SDKError

__all__ = ["MAX_SSH_MESSAGE", "AsyncSSHConnection", "SSHConnection"]

MAX_SSH_MESSAGE: Final = 1 << 20
"""The largest WebSocket message of the SSH stream, in bytes (1 MiB), as the daemon reads it."""

# The largest message that the client sends.
_SEND_CHUNK = 64 * 1024

# The most messages that wait for recv. Then the reader thread waits, so the
# daemon waits too.
_QUEUE = 16

_CLOSED_TEXT = "the SSH connection is closed"


class SSHConnection:
    """A sync byte stream to the SSH server of a sandbox (see Client.dial_ssh).

    It has the socket methods that an SSH client needs: recv, send,
    sendall, settimeout, gettimeout and close. A recv that waits longer
    than the timeout raises TimeoutError (socket.timeout). recv returns b""
    at the end of the stream.
    """

    # The text of the error of a send after close, and the name of the
    # reader thread. DisplayConnection and PortConnection change them.
    _closed_text: ClassVar[str] = _CLOSED_TEXT
    _thread_name: ClassVar[str] = "sandpit-ssh-read"

    def __init__(self, ws: SyncWebSocket) -> None:
        self._ws = ws
        self._queue: queue.Queue[bytes | SDKError | None] = queue.Queue(_QUEUE)
        self._buf = b""
        self._end: SDKError | None = None
        self._ended = False
        self._timeout: float | None = None
        self._lock = threading.Lock()
        threading.Thread(target=self._read, name=self._thread_name, daemon=True).start()

    def _next(self) -> bytes | SDKError | None:
        # Return the next bytes, an error, or None at the end of the stream.
        # An empty message is not the end of the stream.
        try:
            while (item := self._ws.recv()) == b"":
                pass
        except SDKError as err:
            return err
        return item

    def _finish(self) -> None:
        # The reader thread calls it after the end of the stream.
        pass

    def _read(self) -> None:
        while True:
            item = self._next()
            while True:
                try:
                    self._queue.put(item, timeout=0.5)
                    break
                except queue.Full:
                    if self._ws.closed:
                        return
            if not isinstance(item, bytes):
                self._finish()
                return

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *args: object) -> None:
        self.close()

    def settimeout(self, timeout: float | None) -> None:
        """Set the time limit of recv, in seconds. None waits with no limit."""
        self._timeout = timeout

    def gettimeout(self) -> float | None:
        """Return the time limit of recv."""
        return self._timeout

    def recv(self, bufsize: int = 65536) -> bytes:
        """Return up to bufsize bytes. It returns b"" at the end of the stream."""
        with self._lock:
            if not self._buf:
                if self._ended:
                    if self._end is not None:
                        raise self._end
                    return b""
                try:
                    item = self._queue.get(timeout=self._timeout)
                except queue.Empty:
                    raise TimeoutError("timed out") from None
                if isinstance(item, SDKError):
                    self._ended, self._end = True, item
                    raise item
                if item is None:
                    self._ended = True
                    return b""
                self._buf = item
            data, self._buf = self._buf[:bufsize], self._buf[bufsize:]
            return data

    def sendall(self, data: bytes) -> None:
        """Send all the bytes of data."""
        if self._ws.closed:
            raise RequestError(self._closed_text)
        view = memoryview(bytes(data))
        while view:
            self._ws.send(bytes(view[:_SEND_CHUNK]))
            view = view[_SEND_CHUNK:]

    def send(self, data: bytes) -> int:
        """Send the bytes of data, and return their number."""
        self.sendall(data)
        return len(data)

    @property
    def closed(self) -> bool:
        """True after close."""
        return self._ws.closed

    def close(self) -> None:
        """Close the stream. You can call close more than one time."""
        self._ws.close()


class AsyncSSHConnection(anyio.abc.ByteStream):
    """An async byte stream to the SSH server of a sandbox (see AsyncClient.dial_ssh).

    receive raises anyio.EndOfStream at the end of the stream.
    """

    def __init__(self, ws: AsyncWebSocket) -> None:
        self._ws = ws
        self._buf = b""

    async def receive(self, max_bytes: int = 65536) -> bytes:
        while not self._buf:
            message = await self._ws.recv()
            if message is None:
                if self._ws.closed:
                    raise anyio.ClosedResourceError
                raise anyio.EndOfStream
            self._buf = message
        data, self._buf = self._buf[:max_bytes], self._buf[max_bytes:]
        return data

    async def send(self, item: bytes) -> None:
        if self._ws.closed:
            raise anyio.ClosedResourceError
        view = memoryview(bytes(item))
        while view:
            await self._ws.send(bytes(view[:_SEND_CHUNK]))
            view = view[_SEND_CHUNK:]

    async def send_eof(self) -> None:
        """A WebSocket has no half close: close the stream instead."""
        raise NotImplementedError("the SSH stream has no half close; use aclose")

    async def aclose(self) -> None:
        await self._ws.aclose()
