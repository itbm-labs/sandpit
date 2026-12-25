"""Attach to a command session: the attach WebSocket of the API.

Each binary message of the attach WebSocket is one frame: the first byte
is the type, and the other bytes are the payload. The types are the frame
types of the Go SDK (pkg/client). Use Client.attach or AsyncClient.attach
to open a session.

The output comes from the sandbox, so it is untrusted data: escape it
before you show it anywhere but a terminal that the user chose.
"""

from __future__ import annotations

import json
import threading
from collections.abc import AsyncIterable, Callable
from typing import IO, Any, Final, Self

import anyio

from ._ws import AsyncWebSocket, SyncWebSocket
from .errors import DetachedError, RequestError

__all__ = [
    "DEFAULT_DETACH_KEYS",
    "FRAME_CLOSE_STDIN",
    "FRAME_EXIT",
    "FRAME_RESIZE",
    "FRAME_SIGNAL",
    "FRAME_STDERR",
    "FRAME_STDIN",
    "FRAME_STDOUT",
    "MAX_FRAME",
    "AsyncAttachSession",
    "AttachSession",
    "Detacher",
    "decode_frame",
    "encode_frame",
    "parse_exit",
]

FRAME_STDIN: Final = 0
"""Client to daemon: raw bytes for the stdin of the command."""
FRAME_STDOUT: Final = 1
"""Daemon to client: raw bytes from stdout. For a TTY session, all output is stdout."""
FRAME_STDERR: Final = 2
"""Daemon to client: raw bytes from stderr."""
FRAME_RESIZE: Final = 3
"""Client to daemon: the terminal size, {"cols": 80, "rows": 24}."""
FRAME_EXIT: Final = 4
"""Daemon to client: the exit code, {"exit_code": 0}. It is the last frame."""
FRAME_CLOSE_STDIN: Final = 5
"""Client to daemon: close the stdin of the command. The payload is empty."""
FRAME_SIGNAL: Final = 6
"""Client to daemon: send a signal, {"signal": "SIGINT"}."""

MAX_FRAME: Final = 1 << 20
"""The largest payload of a frame, in bytes (1 MiB). The client refuses a larger message."""

DEFAULT_DETACH_KEYS: Final = b"\x10\x11"
"""Ctrl-P Ctrl-Q, as in Docker."""

# The largest payload of a stdin frame that the client sends.
_STDIN_CHUNK = 64 * 1024

# The size of each read from a stdin file.
_STDIN_READ = 32 * 1024

_NO_EXIT_TEXT = "the attach connection closed before the command exited"

_INT64 = 1 << 63


def encode_frame(kind: int, payload: bytes = b"") -> bytes:
    """Return the message of one frame: the type byte, then the payload."""
    if not 0 <= kind <= 255:
        raise ValueError("the frame type must be a byte")
    return bytes([kind]) + bytes(payload)


def decode_frame(message: bytes) -> tuple[int, bytes] | None:
    """Return the type and the payload of a message, or None for an empty message.

    A frame of a type that this SDK does not know is for a later version:
    the session ignores it.
    """
    if not message:
        return None
    return message[0], bytes(message[1:])


def parse_exit(payload: bytes) -> int:
    """Return the exit code of an exit frame.

    The payload must be a JSON object with an integer exit_code. Else it
    raises a RequestError "bad exit frame from the daemon".
    """
    try:
        v = json.loads(payload)
    except (ValueError, RecursionError):
        v = None
    code = v.get("exit_code") if isinstance(v, dict) else None
    if not isinstance(code, int) or isinstance(code, bool) or not -_INT64 <= code < _INT64:
        raise RequestError("bad exit frame from the daemon")
    return code


def _json(value: dict[str, Any]) -> bytes:
    return json.dumps(value, separators=(",", ":")).encode()


class Detacher:
    """Find the detach key sequence in a stream of input bytes.

    feed holds back a partial match until the next bytes show if the
    sequence is complete. The sequence itself is never sent.
    """

    def __init__(self, keys: bytes) -> None:
        self._keys = bytes(keys)
        self._held = b""

    def feed(self, data: bytes) -> tuple[bytes, bool]:
        """Return the bytes to send, and True when the full sequence came.

        After the sequence, the other bytes of data are dropped.
        """
        if not self._keys:
            return bytes(data), False
        out = bytearray()
        held = self._held
        for b in data:
            held += bytes([b])
            while held and not self._keys.startswith(held):
                out.append(held[0])
                held = held[1:]
            if held == self._keys:
                self._held = b""
                return bytes(out), True
        self._held = held
        return bytes(out), False

    def flush(self) -> bytes:
        """Return the bytes of a partial match, and forget them."""
        held, self._held = self._held, b""
        return held


def _write_out(out: IO[bytes] | None, data: bytes) -> None:
    if out is None:
        return
    out.write(data)
    flush = getattr(out, "flush", None)
    if flush is not None:
        flush()


class _Frames:
    # The parts that AttachSession and AsyncAttachSession share.

    exit_code: int | None
    """The exit code of the command, after the exit frame came."""

    def _take(self, message: bytes) -> tuple[int, bytes] | None:
        # Return an output frame, or None for a frame to skip. An exit
        # frame sets exit_code.
        frame = decode_frame(message)
        if frame is None:
            return None
        kind, payload = frame
        if kind == FRAME_EXIT:
            self.exit_code = parse_exit(payload)
            return None
        if kind in (FRAME_STDOUT, FRAME_STDERR):
            return kind, payload
        return None


class AttachSession(_Frames):
    """An attached command session (see Client.attach).

    Read the output with recv, or use run to copy stdin and the output
    until the command exits. close ends the attach: the session keeps
    running in the sandbox. One thread can read while other threads write.
    """

    def __init__(self, ws: SyncWebSocket) -> None:
        self._ws = ws
        self.exit_code = None
        self._detached = False

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *args: object) -> None:
        self.close()

    def _send(self, kind: int, payload: bytes = b"") -> None:
        self._ws.send(encode_frame(kind, payload))

    def write(self, data: bytes) -> None:
        """Send bytes to the stdin of the command."""
        view = memoryview(bytes(data))
        while view:
            self._send(FRAME_STDIN, bytes(view[:_STDIN_CHUNK]))
            view = view[_STDIN_CHUNK:]

    def resize(self, cols: int, rows: int) -> None:
        """Send the terminal size."""
        self._send(FRAME_RESIZE, _json({"cols": int(cols), "rows": int(rows)}))

    def signal(self, name: str) -> None:
        """Send a signal to the command, for example "SIGINT"."""
        self._send(FRAME_SIGNAL, _json({"signal": str(name)}))

    def close_stdin(self) -> None:
        """Close the stdin of the command."""
        self._send(FRAME_CLOSE_STDIN)

    def recv(self) -> tuple[int, bytes] | None:
        """Return the next output frame: (FRAME_STDOUT or FRAME_STDERR, data).

        It returns None after the exit frame: then exit_code has the exit
        code. It raises a DetachedError after close or a detach, and a
        RequestError when the connection ends with no exit frame.
        """
        if self.exit_code is not None:
            return None
        while True:
            message = self._ws.recv()
            if message is None:
                if self._detached or self._ws.closed:
                    raise DetachedError()
                raise RequestError(_NO_EXIT_TEXT)
            frame = self._take(message)
            if frame is not None:
                return frame
            if self.exit_code is not None:
                self._ws.close()
                return None

    def run(
        self,
        *,
        stdin: IO[bytes] | None = None,
        stdout: IO[bytes] | None = None,
        stderr: IO[bytes] | None = None,
        detach_keys: bytes | None = None,
        close_stdin: bool = False,
    ) -> int:
        """Copy stdin and the output until the command exits, and return its exit code.

        stdin is read in a thread of its own until it ends: a read that
        waits can still go on after the attach ends, and the bytes that it
        reads are then dropped. So do not give one stdin that stays open,
        such as sys.stdin.buffer, to more than one attach. detach_keys is a
        key sequence in stdin that ends the attach and leaves the session
        running (DEFAULT_DETACH_KEYS is Ctrl-P Ctrl-Q); None turns detach
        off. close_stdin sends a close-stdin frame at the end of stdin.

        It raises a DetachedError after a detach or close, and a
        RequestError when the connection ends with no exit frame.
        """
        if stdin is not None:
            threading.Thread(
                target=self._copy_stdin,
                args=(stdin, detach_keys, close_stdin),
                name="sandpit-attach-stdin",
                daemon=True,
            ).start()
        while True:
            frame = self.recv()
            if frame is None:
                assert self.exit_code is not None
                return self.exit_code
            kind, data = frame
            _write_out(stdout if kind == FRAME_STDOUT else stderr, data)

    def _copy_stdin(self, stdin: IO[bytes], keys: bytes | None, close_stdin: bool) -> None:
        d = Detacher(keys or b"")
        read: Callable[[int], bytes] = getattr(stdin, "read1", None) or stdin.read
        try:
            while not self._ws.closed:
                data = read(_STDIN_READ)
                if not data:
                    break
                out, detach = d.feed(data)
                if out:
                    self.write(out)
                if detach:
                    self._detached = True
                    self._ws.close()
                    return
            rest = d.flush()
            if rest:
                self.write(rest)
            if close_stdin:
                self.close_stdin()
        except (OSError, ValueError, RequestError):
            # The attach ended, or stdin failed: the output loop ends the run.
            return

    def close(self) -> None:
        """End the attach. The session keeps running in the sandbox."""
        self._ws.close()


class AsyncAttachSession(_Frames):
    """The async form of AttachSession (see AsyncClient.attach)."""

    def __init__(self, ws: AsyncWebSocket) -> None:
        self._ws = ws
        self.exit_code = None
        self._detached = False

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *args: object) -> None:
        await self.aclose()

    async def _send(self, kind: int, payload: bytes = b"") -> None:
        await self._ws.send(encode_frame(kind, payload))

    async def write(self, data: bytes) -> None:
        """Send bytes to the stdin of the command."""
        view = memoryview(bytes(data))
        while view:
            await self._send(FRAME_STDIN, bytes(view[:_STDIN_CHUNK]))
            view = view[_STDIN_CHUNK:]

    async def resize(self, cols: int, rows: int) -> None:
        """Send the terminal size."""
        await self._send(FRAME_RESIZE, _json({"cols": int(cols), "rows": int(rows)}))

    async def signal(self, name: str) -> None:
        """Send a signal to the command, for example "SIGINT"."""
        await self._send(FRAME_SIGNAL, _json({"signal": str(name)}))

    async def close_stdin(self) -> None:
        """Close the stdin of the command."""
        await self._send(FRAME_CLOSE_STDIN)

    async def recv(self) -> tuple[int, bytes] | None:
        """Return the next output frame. See AttachSession.recv."""
        if self.exit_code is not None:
            return None
        while True:
            message = await self._ws.recv()
            if message is None:
                if self._detached or self._ws.closed:
                    raise DetachedError()
                raise RequestError(_NO_EXIT_TEXT)
            frame = self._take(message)
            if frame is not None:
                return frame
            if self.exit_code is not None:
                await self._ws.aclose()
                return None

    async def run(
        self,
        *,
        stdin: AsyncIterable[bytes] | None = None,
        stdout: IO[bytes] | None = None,
        stderr: IO[bytes] | None = None,
        detach_keys: bytes | None = None,
        close_stdin: bool = False,
    ) -> int:
        """Copy stdin and the output until the command exits, and return its exit code.

        stdin is an async iterable of bytes, for example an anyio byte
        stream. See AttachSession.run for the other options.
        """
        code: int | None = None
        failure: Exception | None = None
        async with anyio.create_task_group() as tg:
            if stdin is not None:
                tg.start_soon(self._copy_stdin, stdin, detach_keys, close_stdin)
            try:
                while code is None:
                    frame = await self.recv()
                    if frame is None:
                        code = self.exit_code
                        break
                    kind, data = frame
                    _write_out(stdout if kind == FRAME_STDOUT else stderr, data)
            except Exception as err:
                # Raise the error after the task group, so that it does not
                # come in an exception group.
                failure = err
            finally:
                tg.cancel_scope.cancel()
        if failure is not None:
            raise failure
        assert code is not None
        return code

    async def _copy_stdin(self, stdin: AsyncIterable[bytes], keys: bytes | None, close_stdin: bool) -> None:
        d = Detacher(keys or b"")
        try:
            async for data in stdin:
                out, detach = d.feed(data)
                if out:
                    await self.write(out)
                if detach:
                    self._detached = True
                    await self._ws.aclose()
                    return
            rest = d.flush()
            if rest:
                await self.write(rest)
            if close_stdin:
                await self.close_stdin()
        except (OSError, RequestError, anyio.EndOfStream, anyio.ClosedResourceError, anyio.BrokenResourceError):
            return

    async def aclose(self) -> None:
        """End the attach. The session keeps running in the sandbox."""
        await self._ws.aclose()
