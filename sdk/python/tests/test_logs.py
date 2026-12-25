"""Tests of the log stream of a sandbox: Client.sandbox_logs and AsyncClient.sandbox_logs."""

from __future__ import annotations

import json
import threading
import time
from collections.abc import Callable, Iterator

import anyio
import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

from conftest import Answer, Fake, Raw, Recorded, TestServer
from sandpit_sdk import MAX_LOG_LINE, AsyncClient, Client, LogStream, RequestError, SandpitError
from sandpit_sdk.logs import decode_log_entry
from sandpit_sdk.models import SandboxLogEntry

pytestmark = pytest.mark.anyio

HEAD = b"HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\n"

ONE = b'{"source":"agent","message":"one"}\n'


def lines(*texts: str) -> Callable[[Recorded], Answer]:
    body = "".join(t + "\n" for t in texts).encode()
    return lambda r: Answer(200, body, {"Content-Type": "application/x-ndjson"})


def read(stream: LogStream) -> list[SandboxLogEntry | RequestError]:
    """Read stream to the end, and return the entries and the errors."""
    out: list[SandboxLogEntry | RequestError] = []
    while True:
        try:
            out.append(next(stream))
        except StopIteration:
            return out
        except RequestError as err:
            out.append(err)


@pytest.fixture
def waiting(server: TestServer) -> Iterator[TestServer]:
    """A server that sends one entry and an empty line, and keeps the connection open."""
    stop = threading.Event()
    server.handler = lambda r: Raw(HEAD + b"Connection: close\r\n\r\n" + ONE + b"\n", stop)
    yield server
    stop.set()


def test_logs_of_the_fake(fake: Fake) -> None:
    with Client(fake.host) as c:
        with c.sandbox_logs("sdk-claude") as logs:
            got = [(e.source, e.message) for e in logs]
        assert got == [
            ("helper", 'level=INFO msg="the sandbox runs"'),
            ("agent", "Welcome back."),
            ("agent", "All tests pass."),
        ]
        assert [e.message for e in c.sandbox_logs("sdk-claude", source="agent", tail=1)] == ["All tests pass."]
        with pytest.raises(SandpitError) as info:
            c.sandbox_logs("no-such-sandbox")
        assert info.value.status == 404


async def test_async_logs_of_the_fake(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        async with await c.sandbox_logs("sdk-claude", source="agent", follow=True) as logs:
            assert [e.message async for e in logs] == ["Welcome back.", "All tests pass."]
        with pytest.raises(SandpitError):
            await c.sandbox_logs("no-such-sandbox")


def test_request(server: TestServer) -> None:
    server.handler = lines()
    with Client(server.host) as c:
        assert list(c.sandbox_logs("a b")) == []
        assert list(c.sandbox_logs("sb1", source="helper", tail=0, follow=True)) == []
        with pytest.raises(ValueError):
            c.sandbox_logs("..")
    first, second = server.requests
    assert (first.method, first.path, first.query) == ("GET", "/v1/sandboxes/a%20b/logs", "")
    assert first.headers["accept"] == "application/x-ndjson"
    assert second.path == "/v1/sandboxes/sb1/logs"
    assert sorted(second.query.split("&")) == ["follow=true", "source=helper", "tail=0"]


def test_bad_lines(server: TestServer) -> None:
    bad = ["{", "[1]", '"secret-text"', '{"source":"agent"}', '{"source":1,"message":"a"}']
    bad += ['{"source":"agent","message":"a","time":1}', '{"source":"agent","message":"a","time":"secret-text"}']
    big = '{"source":"agent","message":"' + "z" * MAX_LOG_LINE + '"}'
    server.handler = lines(*bad, "", big, '{"source":"agent","message":"good","time":"2026-01-02T03:04:05Z"}')
    with Client(server.host) as c:
        got = read(c.sandbox_logs("sb1"))
    assert len(got) == len(bad) + 2
    for err in got[:-1]:
        assert isinstance(err, RequestError)
        assert str(err).startswith("bad log entry from the daemon: ")
        assert "secret-text" not in str(err)
    assert "larger than 1 MiB" in str(got[-2])
    last = got[-1]
    assert isinstance(last, SandboxLogEntry)
    assert last.message == "good"


@settings(max_examples=200)
@given(
    st.dictionaries(
        st.sampled_from(["source", "message", "time", "x"]),
        st.one_of(st.text(max_size=8), st.integers(), st.none(), st.lists(st.booleans(), max_size=2)),
    )
)
def test_any_object_gives_an_entry_or_a_request_error(v: dict[str, object]) -> None:
    try:
        entry = decode_log_entry(json.loads(json.dumps(v)))
    except RequestError:
        return
    assert entry.message == v["message"]
    assert entry.source == v["source"]


def test_broken_connection(server: TestServer) -> None:
    server.handler = lambda r: Raw(HEAD + b"Content-Length: 1000\r\n\r\n" + ONE + b'{"source":"ag')
    with Client(server.host) as c:
        stream = c.sandbox_logs("sb1")
        assert next(stream).message == "one"
        with pytest.raises(RequestError):
            next(stream)
        assert list(stream) == []


def test_follow_has_no_read_time_limit(waiting: TestServer) -> None:
    with Client(waiting.host, timeout=0.2) as c:
        with c.sandbox_logs("sb1") as stream:
            next(stream)
            with pytest.raises(RequestError):
                next(stream)
        with c.sandbox_logs("sb1", follow=True) as stream:
            next(stream)
            timer = threading.Timer(0.6, stream.close)
            timer.start()
            start = time.monotonic()
            # close from another thread stops the read that waits.
            assert list(stream) == []
            assert 0.3 < time.monotonic() - start < 5
            timer.join()


async def test_async_close_and_broken_connection(waiting: TestServer) -> None:
    async with AsyncClient(waiting.host, timeout=0.5) as c:
        stream = await c.sandbox_logs("sb1", follow=True)
        assert (await stream.__anext__()).message == "one"
        got: list[SandboxLogEntry] = []

        async def rest() -> None:
            async for e in stream:
                got.append(e)

        with anyio.fail_after(5):
            async with anyio.create_task_group() as tg:
                tg.start_soon(rest)
                await anyio.sleep(0.1)
                await stream.aclose()
        assert got == []
        waiting.handler = lambda r: Raw(HEAD + b"Content-Length: 1000\r\n\r\n" + ONE)
        async with await c.sandbox_logs("sb1") as broken:
            assert (await broken.__anext__()).message == "one"
            with pytest.raises(RequestError):
                await broken.__anext__()
            with pytest.raises(StopAsyncIteration):
                await broken.__anext__()
