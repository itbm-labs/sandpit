"""The event stream of the daemon: GET /v1/events.

Client.events returns an EventStream: an iterator of the events of the
daemon, from server-sent events (text/event-stream). Client.ocsf_events
returns the same events as OCSF records, one JSON object on each line
(application/x-ndjson). When the connection breaks, a stream connects again
with a backoff and sends the ID of the last event (Last-Event-ID), so that
no event is lost. The rules are the rules of the Go SDK (pkg/client).

The events hold data from sandboxes, for example host names and paths, so
they are untrusted: escape them before you show them.
"""

from __future__ import annotations

import collections
import contextlib
import dataclasses
import json
import re
import threading
from collections.abc import AsyncIterator, Awaitable, Callable, Iterator, Sequence
from typing import Any, Final, Generic, Self, TypeVar, cast

import anyio
import httpx2

from ._generated.api.events import get_events as _get_events
from ._generated.models import Event
from ._generated.models.get_events_format import GetEventsFormat
from ._generated.types import UNSET
from ._ws import _abort
from .errors import RequestError, SandpitError, SDKError

__all__ = [
    "MAX_OCSF_RECORD",
    "MAX_SSE_DATA",
    "MAX_SSE_LINE",
    "AsyncEventStream",
    "AsyncOCSFEventStream",
    "EventStream",
    "NDJSONParser",
    "OCSFEventStream",
    "SSEMessage",
    "SSEParser",
    "decode_event",
]

MAX_SSE_LINE: Final = 1 << 20
"""The longest line of the event stream, with its line end, in bytes (1 MiB)."""

MAX_SSE_DATA: Final = 4 << 20
"""The most data of one event, in bytes (4 MiB)."""

MAX_OCSF_RECORD: Final = 4 << 20
"""The largest OCSF record (one line), in bytes (4 MiB)."""

# The first and the longest wait before the stream connects again, in
# seconds, as in the Go SDK.
_FIRST_BACKOFF = 0.2
_MAX_BACKOFF = 5.0

# The largest retry value of the daemon, in milliseconds.
_MAX_RETRY = 60000

_NDJSON = "application/x-ndjson"

_INT = re.compile(rb"[+-]?[0-9]+")
_INT64 = 1 << 63


@dataclasses.dataclass(frozen=True)
class SSEMessage:
    """One server-sent event."""

    id: str | None
    """The ID of the event, or None when the event has no id field."""
    event: str
    """The event type of the event field, or ""."""
    data: str
    """The data lines, joined with line breaks."""
    retry: int | None
    """The retry field: the time to wait before the stream connects again, in milliseconds, or None."""


def _text(b: bytes) -> str:
    return b.decode("utf-8", "replace")


class SSEParser:
    """Parse a text/event-stream, part by part, as the Go SDK does.

    A line ends at a line feed, and a carriage return before it is
    removed. A line with its line end can have at most MAX_SSE_LINE bytes,
    and the data of one event at most MAX_SSE_DATA bytes. Else feed raises
    a RequestError. A message with no data, no ID and no retry, for
    example a comment, gives nothing.
    """

    def __init__(self) -> None:
        self._line = bytearray()
        self._reset()

    def _reset(self) -> None:
        self._id: bytes | None = None
        self._event = b""
        self._data = bytearray()
        self._has_data = False
        self._retry: int | None = None

    def feed(self, data: bytes) -> list[SSEMessage]:
        """Read the next bytes of the stream, and return the messages that they complete."""
        out: list[SSEMessage] = []
        start = 0
        while True:
            i = data.find(b"\n", start)
            if i < 0:
                self._line += data[start:]
                if len(self._line) > MAX_SSE_LINE:
                    raise RequestError("event stream line is too long")
                return out
            if len(self._line) + (i - start) + 1 > MAX_SSE_LINE:
                raise RequestError("event stream line is too long")
            line = bytes(self._line) + data[start:i]
            self._line.clear()
            start = i + 1
            if line.endswith(b"\r"):
                line = line[:-1]
            msg = self._take(line)
            if msg is not None:
                out.append(msg)

    def end(self) -> None:
        """Tell that the stream ended. It raises a RequestError when the last line has no line end."""
        if self._line:
            raise RequestError("the event stream ended in the middle of a line")

    def _take(self, line: bytes) -> SSEMessage | None:
        if not line:
            msg = None
            if self._has_data or self._id is not None or (self._retry is not None and self._retry > 0):
                msg = SSEMessage(
                    id=None if self._id is None else _text(self._id),
                    event=_text(self._event),
                    data=_text(bytes(self._data)),
                    retry=self._retry,
                )
            self._reset()
            return msg
        if line[:1] == b":":
            return None
        field, sep, value = line.partition(b":")
        if sep and value[:1] == b" ":
            value = value[1:]
        if field == b"id":
            if b"\x00" not in value:
                self._id = value
        elif field == b"event":
            self._event = value
        elif field == b"data":
            if self._has_data:
                self._data += b"\n"
            if len(self._data) + len(value) > MAX_SSE_DATA:
                raise RequestError("event data is too large")
            self._data += value
            self._has_data = True
        elif field == b"retry" and _INT.fullmatch(value):
            n = int(value)
            if 0 <= n <= _MAX_RETRY:
                self._retry = n
        return None


_BAD_EVENT = "bad event from the daemon"


def decode_event(msg: SSEMessage) -> Event | None:
    """Return the event of a message, or None for a message with no data.

    The type comes from the event field when the JSON has none, and the
    sequence number from the ID when the JSON has none. It raises a
    RequestError "bad event from the daemon" for data that is not an event.
    """
    if msg.data == "":
        return None
    try:
        d = json.loads(msg.data)
    except (ValueError, RecursionError):
        raise RequestError(_BAD_EVENT) from None
    if not isinstance(d, dict):
        raise RequestError(_BAD_EVENT)
    if not d.get("type"):
        d["type"] = msg.event
    if not d.get("seq") and msg.id is not None and _INT.fullmatch(msg.id.encode()):
        n = int(msg.id)
        if -_INT64 <= n < _INT64:
            d["seq"] = n
    d.setdefault("seq", 0)
    d.setdefault("data", {})
    seq, typ, when, data = d.get("seq"), d.get("type"), d.get("time"), d.get("data")
    if (
        not isinstance(seq, int)
        or isinstance(seq, bool)
        or not isinstance(typ, str)
        or not isinstance(when, str)
        or not isinstance(data, dict)
        or not isinstance(d.get("sandbox", ""), str)
    ):
        raise RequestError(_BAD_EVENT)
    try:
        return Event.from_dict(d)
    except (KeyError, TypeError, ValueError, AttributeError):
        raise RequestError(_BAD_EVENT) from None


def _sequence(record: dict[str, Any]) -> str:
    # Return metadata.sequence of an OCSF record as text, when it is a
    # positive integer, or "".
    meta = record.get("metadata")
    seq = meta.get("sequence") if isinstance(meta, dict) else None
    if isinstance(seq, int) and not isinstance(seq, bool) and 0 < seq < _INT64:
        return str(seq)
    return ""


class NDJSONParser:
    """Parse OCSF records: one JSON object on each line, as the Go SDK does.

    feed and end return each record as a dict, or a RequestError for a
    line that is not a JSON object or that is larger than limit bytes.
    Empty lines give nothing. The last line can have no line end. what is
    the name of a record in the errors.
    """

    def __init__(self, what: str = "OCSF record", limit: int = MAX_OCSF_RECORD) -> None:
        self._what = what
        self._limit = limit
        self._line = bytearray()
        self._over = False

    def feed(self, data: bytes) -> list[dict[str, Any] | RequestError]:
        """Read the next bytes, and return the records of the lines that they complete."""
        out: list[dict[str, Any] | RequestError] = []
        start = 0
        while True:
            i = data.find(b"\n", start)
            part = data[start:] if i < 0 else data[start:i]
            if not self._over:
                self._line += part
                if len(self._line) > self._limit:
                    self._over = True
                    self._line.clear()
            if i < 0:
                return out
            start = i + 1
            out.extend(self._done())

    def end(self) -> list[dict[str, Any] | RequestError]:
        """Return the record of the last line, when it has no line end."""
        if not self._line and not self._over:
            return []
        return self._done()

    def _done(self) -> list[dict[str, Any] | RequestError]:
        line = bytes(self._line).strip()
        over = self._over
        self._line.clear()
        self._over = False
        if over:
            return [self._bad(f"a record is larger than {self._limit >> 20} MiB")]
        if not line:
            return []
        if line[:1] != b"{":
            return [self._bad("a line is not a JSON object")]
        try:
            v = json.loads(line)
        except (ValueError, RecursionError):
            return [self._bad("a line is not valid JSON")]
        if not isinstance(v, dict):
            return [self._bad("a line is not a JSON object")]
        return [v]

    def _bad(self, why: str) -> RequestError:
        return RequestError(f"bad {self._what} from the daemon: {why}")


def events_request(types: Sequence[str] | None, sandbox: str | None, last_event_id: str, ocsf: bool) -> dict[str, Any]:
    """Return the arguments of the request of an event stream."""
    if isinstance(types, str):
        raise TypeError("types must be a list of event types, not one string")
    kw = _get_events._get_kwargs(
        types=",".join(types) if types else UNSET,
        sandbox=sandbox or UNSET,
        format_=GetEventsFormat("ocsf") if ocsf else UNSET,
        last_event_id=last_event_id or UNSET,
    )
    kw["headers"] = {**kw.get("headers", {}), "Accept": _NDJSON if ocsf else "text/event-stream"}
    return kw


def _check_ocsf(resp: httpx2.Response) -> None:
    media = resp.headers.get("content-type", "").split(";", 1)[0].strip().lower()
    if media != _NDJSON:
        raise RequestError("the daemon did not send OCSF records")


T = TypeVar("T")


class _Broken(Exception):
    # The connection of the stream broke or ended.
    def __init__(self, cause: BaseException | None) -> None:
        super().__init__()
        self.cause = cause


class _State(Generic[T]):
    # The parts that the four streams share: the parser, the items that
    # wait, the last event ID, and the reconnect settings.

    def __init__(
        self,
        ocsf: bool,
        last_event_id: str | None,
        reconnect: bool,
        on_reconnect: Callable[[BaseException | None], Any] | None,
    ) -> None:
        self._ocsf = ocsf
        self._last_id = last_event_id or ""
        self._reconnect = reconnect
        self._on_reconnect = on_reconnect
        self._retry = 0.0
        self._pending: collections.deque[Any] = collections.deque()
        self._sse = SSEParser()
        self._ndjson = NDJSONParser()
        self._closed = False

    @property
    def last_event_id(self) -> str:
        """The ID of the last event that the stream returned, or the ID that it started after."""
        return self._last_id

    def _new_connection(self) -> None:
        self._pending.clear()
        self._sse = SSEParser()
        self._ndjson = NDJSONParser()

    def _feed(self, chunk: bytes) -> None:
        if self._ocsf:
            self._pending.extend(self._ndjson.feed(chunk))
        else:
            self._pending.extend(self._sse.feed(chunk))

    def _end(self) -> None:
        if self._ocsf:
            self._pending.extend(self._ndjson.end())
        else:
            self._sse.end()

    def _pop(self) -> Any:
        # Return the next item that waits, or None. It raises a
        # RequestError for an item that is not valid; the stream goes on.
        while self._pending:
            item = self._pending.popleft()
            if self._ocsf:
                if isinstance(item, RequestError):
                    raise item
                seq = _sequence(item)
                if seq:
                    self._last_id = seq
                return item
            msg: SSEMessage = item
            if msg.retry is not None and msg.retry > 0:
                self._retry = msg.retry / 1000
            ev = decode_event(msg)
            if msg.id is not None:
                self._last_id = msg.id
            if ev is not None:
                return ev
        return None

    def _stop(self, err: BaseException | None) -> None:
        # The stream does not connect again: raise the error that broke
        # the connection. After a normal end, the caller stops the
        # iteration.
        if err is not None:
            if isinstance(err, SDKError):
                raise err
            raise RequestError("the event stream broke") from err

    def _wait(self, backoff: float) -> float:
        return max(backoff, self._retry) if not self._ocsf else backoff

    def _fatal(self, err: BaseException) -> bool:
        # The stream does not connect again after these errors.
        if isinstance(err, SandpitError) and 400 <= err.status < 500:
            return True
        return isinstance(err, RequestError) and str(err) == "the daemon did not send OCSF records"


class _SyncStream(_State[T]):
    def __init__(
        self,
        connect: Callable[[str], Any],
        ocsf: bool,
        last_event_id: str | None,
        reconnect: bool,
        on_reconnect: Callable[[BaseException | None], Any] | None,
    ) -> None:
        super().__init__(ocsf, last_event_id, reconnect, on_reconnect)
        self._connect_fn = connect
        self._lock = threading.Lock()
        self._wake = threading.Event()
        self._resp: httpx2.Response | None = None
        self._chunks: Iterator[bytes] | None = None
        self._connect()

    def _connect(self) -> None:
        stream = self._connect_fn(self._last_id)
        resp: httpx2.Response = stream.response
        try:
            if self._ocsf:
                _check_ocsf(resp)
        except BaseException:
            resp.close()
            raise
        with self._lock:
            if self._closed:
                resp.close()
                raise StopIteration
            self._resp = resp
            self._chunks = resp.iter_raw()
        self._new_connection()

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *args: object) -> None:
        self.close()

    def __iter__(self) -> Self:
        return self

    def _read(self) -> T:
        # Return the next item of this connection, or raise _Broken.
        while True:
            item = self._pop()
            if item is not None:
                return cast(T, item)
            chunks = self._chunks
            if chunks is None:
                raise _Broken(None)
            try:
                chunk = next(chunks)
            except StopIteration:
                try:
                    self._end()
                except RequestError as err:
                    raise _Broken(err) from None
                if self._pending:
                    continue
                raise _Broken(None) from None
            except Exception as err:
                raise _Broken(err) from None
            try:
                self._feed(chunk)
            except RequestError as err:
                raise _Broken(err) from None

    def __next__(self) -> T:
        backoff = _FIRST_BACKOFF
        while True:
            if self._closed:
                raise StopIteration
            try:
                return self._read()
            except _Broken as b:
                err = b.cause
            self._drop()
            if self._closed:
                raise StopIteration
            if not self._reconnect:
                self._stop(err)
                raise StopIteration
            if self._on_reconnect is not None:
                self._on_reconnect(err)
            if self._wake.wait(self._wait(backoff)) or self._closed:
                raise StopIteration
            backoff = min(backoff * 2, _MAX_BACKOFF)
            try:
                self._connect()
            except StopIteration:
                raise
            except SDKError as cerr:
                if self._fatal(cerr):
                    raise
                continue
            backoff = _FIRST_BACKOFF

    def _drop(self) -> None:
        with self._lock:
            resp, self._resp, self._chunks = self._resp, None, None
        if resp is not None:
            with contextlib.suppress(Exception):
                resp.close()

    def close(self) -> None:
        """End the stream. A next that waits in another thread then stops the iteration."""
        with self._lock:
            self._closed = True
            resp = self._resp
        self._wake.set()
        if resp is not None:
            stream = resp.extensions.get("network_stream")
            if stream is not None:
                with contextlib.suppress(Exception):
                    _abort(stream)
        self._drop()


class EventStream(_SyncStream[Event]):
    """The events of the daemon (see Client.events).

    Iterate over it to get each event, and close it at the end, or use it
    in a with statement. When the connection breaks, the stream connects
    again (unless reconnect is False), and the iteration goes on. When the
    daemon refuses the new connection (HTTP 4xx), next raises the error. A
    message that is not an event raises a RequestError "bad event from the
    daemon", and the next call reads the next event. close stops the
    iteration, also from another thread.
    """


class OCSFEventStream(_SyncStream[dict[str, Any]]):
    """The events of the daemon as OCSF records (see Client.ocsf_events).

    Each item is one OCSF record as a dict. A record with
    metadata.sequence sets the Last-Event-ID of the next connection. When
    the records have no sequence number, the records of the time with no
    connection are lost. A line that is not a JSON object, or that is
    larger than 4 MiB, raises a RequestError, and the next call reads the
    next line. When the answer is not an OCSF stream, the stream does not
    connect again.
    """


class _AsyncStream(_State[T]):
    def __init__(
        self,
        connect: Callable[[str], Awaitable[Any]],
        ocsf: bool,
        last_event_id: str | None,
        reconnect: bool,
        on_reconnect: Callable[[BaseException | None], Any] | None,
    ) -> None:
        super().__init__(ocsf, last_event_id, reconnect, on_reconnect)
        self._connect_fn = connect
        self._resp: httpx2.Response | None = None
        self._chunks: AsyncIterator[bytes] | None = None
        self._wake = anyio.Event()

    async def _connect(self) -> None:
        stream = await self._connect_fn(self._last_id)
        resp: httpx2.Response = stream.response
        try:
            if self._ocsf:
                _check_ocsf(resp)
        except BaseException:
            await resp.aclose()
            raise
        if self._closed:
            await resp.aclose()
            raise StopAsyncIteration
        self._resp = resp
        self._chunks = resp.aiter_raw()
        self._new_connection()

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *args: object) -> None:
        await self.aclose()

    def __aiter__(self) -> Self:
        return self

    async def _read(self) -> T:
        while True:
            item = self._pop()
            if item is not None:
                return cast(T, item)
            chunks = self._chunks
            if chunks is None:
                raise _Broken(None)
            try:
                chunk = await chunks.__anext__()
            except StopAsyncIteration:
                try:
                    self._end()
                except RequestError as err:
                    raise _Broken(err) from None
                if self._pending:
                    continue
                raise _Broken(None) from None
            except Exception as err:
                raise _Broken(err) from None
            try:
                self._feed(chunk)
            except RequestError as err:
                raise _Broken(err) from None

    async def __anext__(self) -> T:
        backoff = _FIRST_BACKOFF
        while True:
            if self._closed:
                raise StopAsyncIteration
            try:
                return await self._read()
            except _Broken as b:
                err = b.cause
            await self._drop()
            if self._closed:
                raise StopAsyncIteration
            if not self._reconnect:
                self._stop(err)
                raise StopAsyncIteration
            if self._on_reconnect is not None:
                self._on_reconnect(err)
            with anyio.move_on_after(self._wait(backoff)):
                await self._wake.wait()
            if self._closed:
                raise StopAsyncIteration
            backoff = min(backoff * 2, _MAX_BACKOFF)
            try:
                await self._connect()
            except StopAsyncIteration:
                raise
            except SDKError as cerr:
                if self._fatal(cerr):
                    raise
                continue
            backoff = _FIRST_BACKOFF

    async def _drop(self) -> None:
        resp, self._resp, self._chunks = self._resp, None, None
        if resp is not None:
            with anyio.CancelScope(shield=True), contextlib.suppress(Exception):
                await resp.aclose()

    async def aclose(self) -> None:
        """End the stream. An iteration that waits in another task then stops."""
        self._closed = True
        self._wake.set()
        await self._drop()


class AsyncEventStream(_AsyncStream[Event]):
    """The async form of EventStream (see AsyncClient.events)."""


class AsyncOCSFEventStream(_AsyncStream[dict[str, Any]]):
    """The async form of OCSFEventStream (see AsyncClient.ocsf_events)."""
