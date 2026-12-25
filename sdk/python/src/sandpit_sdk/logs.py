"""The logs of a sandbox: GET /v1/sandboxes/{id}/logs.

Client.sandbox_logs returns a LogStream: an iterator of the log entries of
a sandbox, from one JSON object on each line (application/x-ndjson).

The messages of the entries come from a sandbox, so they are untrusted.
The daemon removes the control characters from them.
"""

from __future__ import annotations

import collections
import contextlib
import threading
from collections.abc import AsyncIterator, Iterator
from typing import Any, Final, Self

import anyio
import httpx2

from ._generated.models import SandboxLogEntry
from ._ws import _abort
from .errors import RequestError
from .events import NDJSONParser

__all__ = ["MAX_LOG_LINE", "AsyncLogStream", "LogStream", "decode_log_entry"]

MAX_LOG_LINE: Final = 1 << 20
"""The longest line of the log stream, in bytes (1 MiB)."""


def decode_log_entry(v: dict[str, Any]) -> SandboxLogEntry:
    """Return the log entry of one line of the log stream.

    A line that is not a log entry raises a RequestError that holds no
    part of the line.
    """
    for name in ("source", "message"):
        if not isinstance(v.get(name), str):
            raise RequestError(f"bad log entry from the daemon: the field {name} is not a JSON string")
    try:
        return SandboxLogEntry.from_dict(v)
    except (TypeError, ValueError):
        raise RequestError("bad log entry from the daemon: the time is not valid") from None


class _State:
    # The parts that the two streams share: the parser, and the lines that
    # wait.

    def __init__(self) -> None:
        self._parser = NDJSONParser("log entry", MAX_LOG_LINE)
        self._pending: collections.deque[dict[str, Any] | RequestError] = collections.deque()
        self._ended = False
        self._closed = False

    def _pop(self) -> SandboxLogEntry | None:
        # Return the next entry that waits, or None. It raises a
        # RequestError for a line that is not valid; the stream goes on.
        if not self._pending:
            return None
        item = self._pending.popleft()
        if isinstance(item, RequestError):
            raise item
        return decode_log_entry(item)

    def _feed(self, chunk: bytes) -> None:
        self._pending.extend(self._parser.feed(chunk))

    def _end(self) -> None:
        self._ended = True
        self._pending.extend(self._parser.end())


class LogStream(_State):
    """The log entries of a sandbox (see Client.sandbox_logs).

    Iterate over it to get each entry, and close it at the end, or use it
    in a with statement. The iteration stops at the end of the logs, or,
    with follow, when the sandbox stops. When the connection breaks, next
    raises a RequestError: the stream does not connect again. A line that
    is not a log entry, or that is larger than 1 MiB, raises a
    RequestError, and the next call reads the next line. close stops the
    iteration, also from another thread.
    """

    def __init__(self, response: httpx2.Response) -> None:
        super().__init__()
        self._lock = threading.Lock()
        self._resp = response
        self._chunks: Iterator[bytes] = response.iter_raw()

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *args: object) -> None:
        self.close()

    def __iter__(self) -> Self:
        return self

    def __next__(self) -> SandboxLogEntry:
        while not self._closed:
            entry = self._pop()
            if entry is not None:
                return entry
            if self._ended:
                break
            try:
                self._feed(next(self._chunks))
            except StopIteration:
                self._end()
            except BaseException:
                if self._closed:
                    break
                self.close()
                raise
        self.close()
        raise StopIteration

    def close(self) -> None:
        """End the stream. A next that waits in another thread then stops the iteration."""
        with self._lock:
            if self._closed:
                return
            self._closed = True
        if not self._ended:
            stream = self._resp.extensions.get("network_stream")
            if stream is not None:
                with contextlib.suppress(Exception):
                    _abort(stream)
        with contextlib.suppress(Exception):
            self._resp.close()


class AsyncLogStream(_State):
    """The async form of LogStream (see AsyncClient.sandbox_logs)."""

    def __init__(self, response: httpx2.Response) -> None:
        super().__init__()
        self._resp = response
        self._chunks: AsyncIterator[bytes] = response.aiter_raw()

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *args: object) -> None:
        await self.aclose()

    def __aiter__(self) -> Self:
        return self

    async def __anext__(self) -> SandboxLogEntry:
        while not self._closed:
            entry = self._pop()
            if entry is not None:
                return entry
            if self._ended:
                break
            try:
                self._feed(await self._chunks.__anext__())
            except StopAsyncIteration:
                self._end()
            except Exception:
                if self._closed:
                    break
                await self.aclose()
                raise
        await self.aclose()
        raise StopAsyncIteration

    async def aclose(self) -> None:
        """End the stream. An iteration that waits in another task then stops."""
        if self._closed:
            return
        self._closed = True
        with anyio.CancelScope(shield=True), contextlib.suppress(Exception):
            await self._resp.aclose()
