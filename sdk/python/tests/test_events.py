"""Tests of the event stream: the SSE and NDJSON parsers, reconnects and close."""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Callable
from typing import Any

import anyio
import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

from conftest import Answer, Fake, Raw, Recorded, TestServer
from sandpit_sdk import (
    MAX_OCSF_RECORD,
    MAX_SSE_DATA,
    MAX_SSE_LINE,
    AsyncClient,
    Client,
    RequestError,
    SandpitError,
)
from sandpit_sdk.events import NDJSONParser, SSEMessage, SSEParser, decode_event

pytestmark = pytest.mark.anyio

EVENT = {"seq": 7, "type": "sandbox.state", "time": "2026-01-01T00:00:00Z", "data": {"state": "running"}}


def feed_all(p: SSEParser, data: bytes, cuts: list[int]) -> list[SSEMessage]:
    out: list[SSEMessage] = []
    last = 0
    for cut in sorted(c % (len(data) + 1) for c in cuts):
        out += p.feed(data[last:cut])
        last = cut
    out += p.feed(data[last:])
    p.end()
    return out


# A field value: no line end and no NUL.
_VALUE = st.text(st.characters(blacklist_characters="\r\n\x00", blacklist_categories=("Cs",)), max_size=12)
_MESSAGE = st.tuples(
    st.one_of(st.none(), _VALUE),
    _VALUE,
    st.lists(_VALUE, max_size=3),
    st.one_of(st.none(), st.integers(0, 60000)),
    st.booleans(),
)


@settings(max_examples=300)
@given(st.lists(_MESSAGE, max_size=6), st.lists(st.integers(0, 10_000), max_size=8), st.booleans())
def test_sse_round_trip(messages: list[Any], cuts: list[int], crlf: bool) -> None:
    end = "\r\n" if crlf else "\n"
    text = ""
    want: list[SSEMessage] = []
    for msg_id, event, lines, retry, comment in messages:
        if comment:
            text += ": keep-alive" + end
        if msg_id is not None:
            text += f"id: {msg_id}{end}"
        if event:
            text += f"event: {event}{end}"
        for line in lines:
            text += f"data: {line}{end}"
        if retry is not None:
            text += f"retry: {retry}{end}"
        text += end
        if lines or msg_id is not None or (retry is not None and retry > 0):
            want.append(SSEMessage(id=msg_id, event=event, data="\n".join(lines), retry=retry))
    assert feed_all(SSEParser(), text.encode(), cuts) == want


@settings(max_examples=300)
@given(st.lists(st.binary(max_size=64), max_size=10))
def test_sse_any_bytes(chunks: list[bytes]) -> None:
    p = SSEParser()
    try:
        for c in chunks:
            for msg in p.feed(c):
                assert isinstance(msg, SSEMessage)
                try:
                    decode_event(msg)
                except RequestError as err:
                    assert str(err) == "bad event from the daemon"
        p.end()
    except RequestError:
        pass


def test_sse_fields() -> None:
    p = SSEParser()
    got = p.feed(b"id:1\nid: x\x00y\nevent:e\ndata:a\ndata:  b\nretry: 99999\nretry: x\nunknown: 1\ndata\n\n")
    assert got == [SSEMessage(id="1", event="e", data="a\n b\n", retry=None)]
    # A comment alone gives nothing, and an ID alone gives a message.
    assert p.feed(b": hello\n\nid: 9\n\n") == [SSEMessage(id="9", event="", data="", retry=None)]
    assert p.feed(b"retry: 0\n\nretry: 5\n\n") == [SSEMessage(id=None, event="", data="", retry=5)]


def test_sse_limits() -> None:
    p = SSEParser()
    # A line with its line end can have MAX_SSE_LINE bytes.
    line = b"data: " + b"x" * (MAX_SSE_LINE - 7) + b"\n"
    assert len(line) == MAX_SSE_LINE
    assert p.feed(line[:100]) == []
    assert p.feed(line[100:] + b"\n")[0].data == "x" * (MAX_SSE_LINE - 7)
    with pytest.raises(RequestError, match="event stream line is too long"):
        SSEParser().feed(b"data: " + b"x" * MAX_SSE_LINE)
    with pytest.raises(RequestError, match="event stream line is too long"):
        SSEParser().feed(b"data: " + b"x" * (MAX_SSE_LINE - 6) + b"\n")
    p = SSEParser()
    part = b"data: " + b"y" * (MAX_SSE_LINE - 8) + b"\n"
    with pytest.raises(RequestError, match="event data is too large"):
        for _ in range(MAX_SSE_DATA // (MAX_SSE_LINE - 8) + 1):
            p.feed(part)
    p = SSEParser()
    p.feed(b"data: x")
    with pytest.raises(RequestError, match="ended in the middle of a line"):
        p.end()


def test_decode_event() -> None:
    ev = decode_event(SSEMessage(id="7", event="sandbox.state", data=json.dumps(EVENT), retry=None))
    assert ev is not None
    assert ev.seq == 7
    assert ev.type_ == "sandbox.state"
    # The type comes from the event field, and the sequence from the ID.
    d = dict(EVENT)
    del d["type"], d["seq"]
    ev = decode_event(SSEMessage(id="12", event="network.decision", data=json.dumps(d), retry=None))
    assert ev is not None
    assert (ev.seq, ev.type_) == (12, "network.decision")
    assert decode_event(SSEMessage(id="1", event="", data="", retry=None)) is None
    for bad in ["{", "[]", "1", '{"type": 1, "time": "t"}', '{"type": "x"}', '{"type": "x", "time": "t", "seq": true}']:
        with pytest.raises(RequestError, match="^bad event from the daemon$"):
            decode_event(SSEMessage(id=None, event="", data=bad, retry=None))


_RECORD = st.dictionaries(
    st.text(max_size=5), st.one_of(st.integers(), st.text(max_size=8), st.booleans(), st.none()), max_size=4
)


@settings(max_examples=200)
@given(st.lists(_RECORD, max_size=6), st.lists(st.integers(0, 10_000), max_size=6), st.booleans())
def test_ndjson_round_trip(records: list[dict[str, Any]], cuts: list[int], last_line_end: bool) -> None:
    data = b"\n".join(json.dumps(r).encode() for r in records)
    if last_line_end and records:
        data += b"\n"
    p = NDJSONParser()
    got: list[Any] = []
    last = 0
    for cut in sorted(c % (len(data) + 1) for c in cuts):
        got += p.feed(data[last:cut])
        last = cut
    got += p.feed(data[last:])
    got += p.end()
    assert got == records


def test_ndjson_bad_lines() -> None:
    p = NDJSONParser()
    got = p.feed(b'[1]\n{"a": 1}\n\nnot json\n{"b"\n')
    assert got[1] == {"a": 1}
    assert [str(e) for e in got if isinstance(e, RequestError)] == [
        "bad OCSF record from the daemon: a line is not a JSON object",
        "bad OCSF record from the daemon: a line is not a JSON object",
        "bad OCSF record from the daemon: a line is not valid JSON",
    ]
    big = b'{"x": "' + b"z" * MAX_OCSF_RECORD + b'"}\n{"ok": true}\n'
    got = p.feed(big[:1000]) + p.feed(big[1000:])
    assert isinstance(got[0], RequestError)
    assert "larger than 4 MiB" in str(got[0])
    assert got[1] == {"ok": True}


def test_events_from_the_fake_connect_again(fakes: Callable[..., Fake]) -> None:
    f = fakes("--events", "50ms", "--drop-events", "2")
    breaks: list[BaseException | None] = []
    with Client(f.host) as c, c.events(on_reconnect=breaks.append) as stream:
        seqs = []
        for ev in stream:
            seqs.append(ev.seq)
            assert ev.type_ == "network.decision"
            assert stream.last_event_id == str(ev.seq)
            if len(seqs) == 5:
                break
    # The stream sent the ID of the last event, so no event is lost.
    assert seqs == list(range(seqs[0], seqs[0] + 5))
    assert len(breaks) >= 1


def test_events_with_no_reconnect(fakes: Callable[..., Fake]) -> None:
    f = fakes("--events", "50ms", "--drop-events", "1")
    with Client(f.host) as c, c.events(reconnect=False) as stream:
        got = []
        with pytest.raises(RequestError):
            for ev in stream:
                got.append(ev)
        assert len(got) == 1


def test_ocsf_events_from_the_fake(fakes: Callable[..., Fake]) -> None:
    f = fakes("--events", "50ms")
    with Client(f.host) as c, c.ocsf_events() as stream:
        records = []
        for rec in stream:
            records.append(rec)
            if len(records) == 3:
                break
        assert all(isinstance(r, dict) for r in records)
        seqs = [r["metadata"]["sequence"] for r in records]
        assert seqs == sorted(seqs)
        assert stream.last_event_id == str(seqs[-1])


def test_close_from_another_thread(fake: Fake) -> None:
    with Client(fake.host) as c:
        stream = c.events()
        timer = threading.Timer(0.3, stream.close)
        timer.start()
        start = time.monotonic()
        assert list(stream) == []
        assert time.monotonic() - start < 5
        timer.join()


def test_refused_stream(fakes: Callable[..., Fake]) -> None:
    f = fakes("--require-token")
    with Client(f.host) as c, pytest.raises(SandpitError) as info:
        c.events()
    assert info.value.code == "unauthenticated"


def _sse(body: bytes) -> Raw:
    return Raw(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n" + body)


def test_request_and_last_event_id(server: TestServer) -> None:
    def handler(r: Recorded) -> Any:
        if len(server.requests) == 1:
            return _sse(b"retry: 10\nid: 7\nevent: sandbox.state\ndata: " + json.dumps(EVENT).encode() + b"\n\n")
        return Answer(404, b'{"error": {"code": "not_found", "message": "gone"}}', {"Content-Type": "application/json"})

    server.handler = handler
    with Client(server.host, timeout=0.5) as c:
        stream = c.events(types=["sandbox.state", "network.decision"], sandbox="sb1", last_event_id="3")
        ev = next(stream)
        assert ev.seq == 7
        # The second connection gets a 4xx answer: the stream stops with it.
        with pytest.raises(SandpitError) as info:
            next(stream)
        assert info.value.status == 404
        stream.close()
    first, second = server.requests
    assert first.path == "/v1/events"
    assert sorted(first.query.split("&")) == ["sandbox=sb1", "types=sandbox.state%2Cnetwork.decision"]
    assert first.headers["accept"] == "text/event-stream"
    assert first.headers["last-event-id"] == "3"
    assert second.headers["last-event-id"] == "7"


def test_ocsf_needs_json_lines(server: TestServer) -> None:
    server.handler = lambda r: _sse(b"data: {}\n\n")
    with Client(server.host) as c, pytest.raises(RequestError, match="did not send OCSF records"):
        c.ocsf_events()
    assert server.requests[0].query == "format=ocsf"
    assert server.requests[0].headers["accept"] == "application/x-ndjson"


def test_types_must_be_a_list(fake: Fake) -> None:
    with Client(fake.host) as c, pytest.raises(TypeError):
        c.events(types="sandbox.state")  # type: ignore[arg-type]


async def test_async_events(fakes: Callable[..., Fake]) -> None:
    f = fakes("--events", "50ms", "--drop-events", "2")
    async with AsyncClient(f.host) as c:
        stream = await c.events()
        seqs = []
        async for ev in stream:
            seqs.append(ev.seq)
            if len(seqs) == 4:
                break
        await stream.aclose()
        assert seqs == list(range(seqs[0], seqs[0] + 4))
        ocsf = await c.ocsf_events()
        async with ocsf:
            rec = await ocsf.__anext__()
            assert isinstance(rec, dict)


async def test_async_close_stops_the_iteration(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        stream = await c.events()
        got: list[Any] = []

        async def read() -> None:
            async for ev in stream:
                got.append(ev)

        with anyio.fail_after(5):
            async with anyio.create_task_group() as tg:
                tg.start_soon(read)
                await anyio.sleep(0.2)
                await stream.aclose()
        assert got == []
