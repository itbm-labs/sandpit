"""WebSocket connections over the transports of the SDK.

The attach and the SSH streams of the API are WebSockets. The SDK sends the
request for a WebSocket through its own transport, so the rules of the
transport apply: the peer check of a local socket, mutual TLS, the ssh
program for an ssh:// host, the token in the Authorization header, and no
headers of a web browser. The frames come from the sans-I/O protocol of the
websockets package.

Each message is a binary message. A text message from the daemon is
dropped. The limit of a message applies to a message of more than one
frame too.
"""

from __future__ import annotations

import base64
import collections
import contextlib
import hashlib
import os
import socket
import threading
from typing import Any

import anyio
import httpcore2
from websockets.frames import Frame, Opcode
from websockets.protocol import Protocol, Side, State

from .errors import RequestError, SDKError, UnreachableError, error_from_body
from .transport import _HTTPCORE_ERRORS, MAX_ERROR_BODY, _map_error, _restore_cause

__all__: list[str] = []

# The GUID of RFC 6455 for the Sec-WebSocket-Accept header.
_GUID = b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

# The size of each read from the connection.
_READ_SIZE = 64 * 1024

# How long close waits to send the close frame, in seconds.
_CLOSE_WAIT = 2.0


def handshake() -> tuple[str, dict[str, str]]:
    """Return a new key and the headers of a request for a WebSocket."""
    key = base64.b64encode(os.urandom(16)).decode("ascii")
    headers = {
        "Connection": "Upgrade",
        "Upgrade": "websocket",
        "Sec-WebSocket-Key": key,
        "Sec-WebSocket-Version": "13",
    }
    return key, headers


def _header(resp: httpcore2.Response, name: bytes) -> str:
    values = [v.decode("latin-1") for k, v in resp.headers if k.lower() == name]
    return ",".join(values)


def check_accept(resp: httpcore2.Response, key: str) -> None:
    """Check the 101 answer of the daemon to a request for a WebSocket."""
    want = base64.b64encode(hashlib.sha1(key.encode("ascii") + _GUID).digest()).decode("ascii")
    upgrade = _header(resp, b"upgrade").strip().lower()
    connection = [t.strip().lower() for t in _header(resp, b"connection").split(",")]
    if (
        upgrade != "websocket"
        or "upgrade" not in connection
        or _header(resp, b"sec-websocket-accept").strip() != want
        or _header(resp, b"sec-websocket-extensions")
        or _header(resp, b"sec-websocket-protocol")
    ):
        raise RequestError("the answer of the daemon is not a valid WebSocket handshake")


def _abort(stream: Any) -> None:
    # Wake a read or a write that waits in another thread: the ssh stream
    # and the Unix socket stream have an abort function. For another
    # socket, shut it down. socket.socket.shutdown also works for a TLS
    # socket, and does not change its TLS state.
    abort = stream.get_extra_info("sandpit.abort")
    if callable(abort):
        abort()
        return
    sock = stream.get_extra_info("socket")
    if isinstance(sock, socket.socket):
        with contextlib.suppress(OSError):
            socket.socket.shutdown(sock, socket.SHUT_RDWR)


def _io_error(err: BaseException, display: str) -> SDKError:
    # Map an error of a read or a write on the connection.
    if isinstance(err, UnreachableError):
        _restore_cause(err)
        return err
    if isinstance(err, _HTTPCORE_ERRORS):
        mapped = _map_error(err, display)
        if isinstance(err.__cause__, OSError):
            mapped.__cause__ = err.__cause__
        return mapped
    text = err.strerror if isinstance(err, OSError) and err.strerror else type(err).__name__
    return RequestError(f"request to the Sandpit daemon failed: {text.lower()}", retryable=False)


class _Messages:
    # The protocol state and the messages of one WebSocket. The callers
    # hold the lock of the WebSocket.

    def __init__(self, max_message: int) -> None:
        self.proto = Protocol(Side.CLIENT, state=State.OPEN, max_size=max_message)
        self.max_message = max_message
        self.parts: list[bytes] = []
        self.binary = False
        self.messages: collections.deque[bytes] = collections.deque()
        self.out: collections.deque[bytes] = collections.deque()
        self.ended = False
        self.error: SDKError | None = None

    def feed(self, data: bytes) -> None:
        if data:
            self.proto.receive_data(data)
        else:
            self.proto.receive_eof()
            self.ended = True
        for event in self.proto.events_received():
            if isinstance(event, Frame):
                self._frame(event)
        self._take_output()
        exc = self.proto.parser_exc
        if exc is not None and self.error is None and not isinstance(exc, EOFError):
            self.ended = True
            if type(exc).__name__ == "PayloadTooBig":
                self.error = RequestError(f"the daemon sent a WebSocket message larger than {self.max_message} bytes")
            else:
                self.error = RequestError("the daemon sent a WebSocket frame that is not valid")
        if self.proto.state is State.CLOSED or self.proto.close_rcvd is not None:
            self.ended = True

    def _frame(self, f: Frame) -> None:
        if f.opcode in (Opcode.BINARY, Opcode.TEXT):
            self.parts = [bytes(f.data)]
            self.binary = f.opcode is Opcode.BINARY
        elif f.opcode is Opcode.CONT:
            self.parts.append(bytes(f.data))
        else:
            return
        if f.fin:
            if self.binary:
                self.messages.append(b"".join(self.parts))
            self.parts = []

    def _take_output(self) -> None:
        for data in self.proto.data_to_send():
            if data:
                self.out.append(data)

    def send(self, data: bytes) -> None:
        self.proto.send_binary(data)
        self._take_output()

    def close(self) -> None:
        if self.proto.state is State.OPEN:
            self.proto.send_close(1000)
            self._take_output()


class SyncWebSocket:
    """A WebSocket over a connection of DaemonTransport.

    One thread can read with recv while other threads send. close works
    from any thread, and wakes a recv that waits.
    """

    def __init__(self, resp: httpcore2.Response, max_message: int, display: str) -> None:
        self._resp = resp
        self._stream = resp.extensions["network_stream"]
        self._display = display
        self._m = _Messages(max_message)
        self._lock = threading.Lock()
        self._write_lock = threading.Lock()
        self._read_lock = threading.Lock()
        self._closing = False
        self._closed = False

    def _flush(self, wait: bool) -> None:
        # Write the bytes that the protocol made, in order. The thread that
        # holds the write lock writes them all. A reader does not wait for
        # the write lock, so a write that waits for the daemon cannot stop
        # the reads.
        while True:
            if not self._write_lock.acquire(blocking=wait):
                return
            try:
                while True:
                    with self._lock:
                        if not self._m.out:
                            break
                        data = self._m.out.popleft()
                    self._stream.write(data, None)
            finally:
                self._write_lock.release()
            with self._lock:
                if not self._m.out:
                    return
            wait = False

    def _io_error(self, err: BaseException) -> SDKError:
        return _io_error(err, self._display)

    def recv(self) -> bytes | None:
        """Return the next binary message, or None when the WebSocket has ended."""
        with self._read_lock:
            while True:
                with self._lock:
                    if self._m.messages:
                        return self._m.messages.popleft()
                    if self._m.ended or self._closed:
                        if self._m.error is not None and not self._closed:
                            raise self._m.error
                        return None
                try:
                    data = self._stream.read(_READ_SIZE, None)
                except (UnreachableError, OSError, *_HTTPCORE_ERRORS) as err:
                    if self._closed:
                        return None
                    raise self._io_error(err) from None
                with self._lock:
                    self._m.feed(data)
                try:
                    self._flush(False)
                except (UnreachableError, OSError, *_HTTPCORE_ERRORS):
                    pass

    def send(self, data: bytes) -> None:
        """Send one binary message."""
        with self._lock:
            if self._closing:
                raise RequestError("the WebSocket is closed")
            if self._m.proto.state is not State.OPEN:
                raise RequestError("the daemon closed the WebSocket")
            self._m.send(bytes(data))
        try:
            self._flush(True)
        except (UnreachableError, OSError, *_HTTPCORE_ERRORS) as err:
            if self._closed:
                raise RequestError("the WebSocket is closed") from None
            raise self._io_error(err) from None

    @property
    def closed(self) -> bool:
        """True from the start of close."""
        return self._closing

    def close(self) -> None:
        """Send a close frame, and close the connection. You can call close more than one time."""
        with self._lock:
            if self._closing:
                return
            self._closing = True
            self._m.close()
        # A write that waits for the daemon must not stop the close.
        timer = threading.Timer(_CLOSE_WAIT, _abort, (self._stream,))
        timer.daemon = True
        timer.start()
        try:
            if self._write_lock.acquire(timeout=_CLOSE_WAIT):
                self._write_lock.release()
                self._flush(False)
        except (UnreachableError, OSError, *_HTTPCORE_ERRORS):
            pass
        finally:
            timer.cancel()
        with self._lock:
            self._closed = True
        # Wake a recv that waits, and let it stop before the socket closes:
        # a read must not use a closed file descriptor.
        _abort(self._stream)
        if self._read_lock.acquire(timeout=_CLOSE_WAIT):
            self._read_lock.release()
        with contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS):
            self._resp.close()


class AsyncWebSocket:
    """The async form of SyncWebSocket, for a connection of AsyncDaemonTransport."""

    def __init__(self, resp: httpcore2.Response, max_message: int, display: str) -> None:
        self._resp = resp
        self._stream = resp.extensions["network_stream"]
        self._display = display
        self._m = _Messages(max_message)
        self._write_lock = anyio.Lock()
        self._read_lock = anyio.Lock()
        self._closing = False
        self._closed = False

    async def _flush(self, wait: bool) -> None:
        while True:
            if wait:
                await self._write_lock.acquire()
            else:
                try:
                    self._write_lock.acquire_nowait()
                except anyio.WouldBlock:
                    return
            try:
                while self._m.out:
                    await self._stream.write(self._m.out.popleft(), None)
            finally:
                self._write_lock.release()
            if not self._m.out:
                return
            wait = False

    def _io_error(self, err: BaseException) -> SDKError:
        return _io_error(err, self._display)

    async def recv(self) -> bytes | None:
        """Return the next binary message, or None when the WebSocket has ended."""
        async with self._read_lock:
            while True:
                if self._m.messages:
                    return self._m.messages.popleft()
                if self._m.ended or self._closed:
                    if self._m.error is not None and not self._closed:
                        raise self._m.error
                    return None
                try:
                    data = await self._stream.read(_READ_SIZE, None)
                except (UnreachableError, OSError, *_HTTPCORE_ERRORS) as err:
                    if self._closed:
                        return None
                    raise self._io_error(err) from None
                self._m.feed(data)
                with contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS):
                    await self._flush(False)

    async def send(self, data: bytes) -> None:
        """Send one binary message."""
        if self._closing:
            raise RequestError("the WebSocket is closed")
        if self._m.proto.state is not State.OPEN:
            raise RequestError("the daemon closed the WebSocket")
        self._m.send(bytes(data))
        try:
            await self._flush(True)
        except (UnreachableError, OSError, *_HTTPCORE_ERRORS) as err:
            if self._closed:
                raise RequestError("the WebSocket is closed") from None
            raise self._io_error(err) from None

    @property
    def closed(self) -> bool:
        """True from the start of aclose."""
        return self._closing

    async def aclose(self) -> None:
        """Send a close frame, and close the connection. You can call aclose more than one time."""
        if self._closing:
            return
        self._closing = True
        self._m.close()
        with (
            anyio.move_on_after(_CLOSE_WAIT, shield=True),
            contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS),
        ):
            await self._flush(True)
        self._closed = True
        # Wake a recv that waits, and let it stop before the connection
        # closes. A close of anyio while a read waits can make the event
        # loop set a result of a future two times.
        _abort(self._stream)
        with anyio.move_on_after(_CLOSE_WAIT, shield=True):
            await self._read_lock.acquire()
            self._read_lock.release()
        with anyio.CancelScope(shield=True), contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS):
            await self._resp.aclose()


def _read_error_body(resp: httpcore2.Response) -> bytes:
    data = bytearray()
    stream: Any = resp.stream
    for chunk in stream:
        data += chunk
        if len(data) >= MAX_ERROR_BODY:
            break
    return bytes(data[:MAX_ERROR_BODY])


async def _aread_error_body(resp: httpcore2.Response) -> bytes:
    data = bytearray()
    stream: Any = resp.stream
    async for chunk in stream:
        data += chunk
        if len(data) >= MAX_ERROR_BODY:
            break
    return bytes(data[:MAX_ERROR_BODY])


def connect(transport: Any, request: Any, key: str, max_message: int, display: str) -> SyncWebSocket:
    """Send the request for a WebSocket through a DaemonTransport, and check the answer."""
    resp: httpcore2.Response = transport._upgrade(request)
    try:
        if resp.status != 101:
            try:
                body = _read_error_body(resp)
            except _HTTPCORE_ERRORS as err:
                raise _map_error(err, display) from None
            raise error_from_body(resp.status, body)
        check_accept(resp, key)
        return SyncWebSocket(resp, max_message, display)
    except BaseException:
        with contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS):
            resp.close()
        raise


async def connect_async(transport: Any, request: Any, key: str, max_message: int, display: str) -> AsyncWebSocket:
    """The async form of connect, through an AsyncDaemonTransport."""
    resp: httpcore2.Response = await transport._upgrade(request)
    try:
        if resp.status != 101:
            try:
                body = await _aread_error_body(resp)
            except _HTTPCORE_ERRORS as err:
                raise _map_error(err, display) from None
            raise error_from_body(resp.status, body)
        check_accept(resp, key)
        return AsyncWebSocket(resp, max_message, display)
    except BaseException:
        with anyio.CancelScope(shield=True), contextlib.suppress(UnreachableError, OSError, *_HTTPCORE_ERRORS):
            await resp.aclose()
        raise
