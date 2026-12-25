"""Tests of attach: the frame codec, the detach keys, and sessions on the fake daemon."""

from __future__ import annotations

import asyncio
import io
import json
import threading
from collections.abc import AsyncIterator

import anyio
import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

from conftest import Fake, TestServer, upgrade, ws_frame
from sandpit_sdk import DEFAULT_DETACH_KEYS, MAX_FRAME, AsyncClient, Client, DetachedError, RequestError, SandpitError
from sandpit_sdk.attach import (
    FRAME_EXIT,
    FRAME_RESIZE,
    FRAME_STDERR,
    FRAME_STDOUT,
    Detacher,
    decode_frame,
    encode_frame,
    parse_exit,
)

pytestmark = pytest.mark.anyio


@settings(max_examples=300)
@given(st.integers(0, 255), st.binary(max_size=200))
def test_frame_round_trip(kind: int, payload: bytes) -> None:
    assert decode_frame(encode_frame(kind, payload)) == (kind, payload)


@settings(max_examples=300)
@given(st.binary(max_size=64))
def test_decode_any_message(message: bytes) -> None:
    frame = decode_frame(message)
    if not message:
        assert frame is None
    else:
        assert frame == (message[0], message[1:])
        try:
            code = parse_exit(frame[1])
        except RequestError as err:
            assert str(err) == "bad exit frame from the daemon"
        else:
            assert isinstance(code, int)


@settings(max_examples=300)
@given(st.integers(-(1 << 63), (1 << 63) - 1))
def test_parse_exit(code: int) -> None:
    assert parse_exit(json.dumps({"exit_code": code}).encode()) == code


def test_bad_exit_frames() -> None:
    for bad in [b"", b"{", b"[]", b'{"exit_code": "1"}', b'{"exit_code": true}', b'{"exit_code": 1.5}', b"{}"]:
        with pytest.raises(RequestError, match="^bad exit frame from the daemon$"):
            parse_exit(bad)
    with pytest.raises(RequestError):
        parse_exit(json.dumps({"exit_code": 1 << 63}).encode())
    with pytest.raises(ValueError):
        encode_frame(256)


@settings(max_examples=500)
@given(st.binary(min_size=1, max_size=3), st.binary(max_size=40), st.lists(st.integers(0, 40), max_size=5))
def test_detacher(keys: bytes, data: bytes, cuts: list[int]) -> None:
    d = Detacher(keys)
    out = bytearray()
    detached = False
    last = 0
    for cut in [*sorted(c % (len(data) + 1) for c in cuts), len(data)]:
        part, detached = d.feed(data[last:cut])
        out += part
        last = cut
        if detached:
            break
    if not detached:
        out += d.flush()
    i = data.find(keys)
    if i >= 0:
        assert detached
        assert bytes(out) == data[:i]
    else:
        assert not detached
        assert bytes(out) == data


def test_detacher_with_no_keys() -> None:
    assert Detacher(b"").feed(DEFAULT_DETACH_KEYS) == (DEFAULT_DETACH_KEYS, False)


def exec_id(c: Client, *cmd: str) -> str:
    return str(c.create_exec("sdk-claude", {"cmd": list(cmd)}).id)


def test_echo_and_exit_codes(fake: Fake) -> None:
    with Client(fake.host) as c:
        with c.attach(exec_id(c, "echo", "hello", "world"), cols=100, rows=30) as a:
            out = io.BytesIO()
            assert a.run(stdout=out) == 0
            assert out.getvalue() == b"hello world\n"
            assert a.exit_code == 0
            # After the exit, recv returns None.
            assert a.recv() is None
        with c.attach(exec_id(c, "exit", "3")) as a:
            assert a.run() == 3
        with c.attach(exec_id(c, "stderr", "it failed")) as a:
            out, err = io.BytesIO(), io.BytesIO()
            assert a.run(stdout=out, stderr=err) == 1
            assert out.getvalue() == b""
            assert b"it failed" in err.getvalue()


def test_stdin_and_recv(fake: Fake) -> None:
    with Client(fake.host) as c, c.attach(exec_id(c, "cat")) as a:
        a.write(b"one\n")
        got = b""
        while got != b"one\n":
            frame = a.recv()
            assert frame is not None
            assert frame[0] == FRAME_STDOUT
            got += frame[1]
        # Read during the write: cat stops reading when nobody reads its
        # output, and the socket buffers on macOS hold only some KiB.
        big = b"x" * 4_000_000

        def write() -> None:
            a.write(big)
            a.close_stdin()

        writer = threading.Thread(target=write)
        writer.start()
        rest = io.BytesIO()
        assert a.run(stdout=rest) == 0
        writer.join()
        assert rest.getvalue() == big


def test_signal(fake: Fake) -> None:
    with Client(fake.host) as c, c.attach(exec_id(c, "wait-signal")) as a:
        a.resize(80, 24)
        a.signal("SIGINT")
        out = io.BytesIO()
        assert a.run(stdout=out) == 130
        assert b"SIGINT" in out.getvalue()


def test_detach_keeps_the_session(fake: Fake) -> None:
    with Client(fake.host) as c:
        ex = exec_id(c, "cat")
        with c.attach(ex) as a:
            with pytest.raises(DetachedError):
                a.run(stdin=io.BytesIO(b"abc" + DEFAULT_DETACH_KEYS + b"dropped"), detach_keys=DEFAULT_DETACH_KEYS)
            with pytest.raises(DetachedError):
                a.recv()
        # The command still runs: attach again and end it.
        with c.attach(ex) as a:
            out = io.BytesIO()
            assert a.run(stdin=io.BytesIO(b"more"), stdout=out, close_stdin=True) == 0
            assert out.getvalue().endswith(b"more")


def test_close_ends_a_waiting_recv(fake: Fake) -> None:
    with Client(fake.host) as c:
        a = c.attach(exec_id(c, "cat"))
        threading.Timer(0.2, a.close).start()
        with pytest.raises(DetachedError):
            a.recv()


def test_attach_to_an_unknown_session(fake: Fake) -> None:
    with Client(fake.host) as c, pytest.raises(SandpitError) as info:
        c.attach("no-such-exec")
    assert info.value.code == "not_found"


def test_request_of_the_websocket(server: TestServer) -> None:
    frames = (
        ws_frame(bytes([7]) + b"later")  # a type of a later version
        + ws_frame(b"text", opcode=0x1)  # a text message
        + ws_frame(bytes([FRAME_STDOUT]) + b"out")
        + ws_frame(bytes([FRAME_STDERR]) + b"err")
        + ws_frame(bytes([FRAME_EXIT]) + b'{"exit_code": 5}')
    )
    server.handler = lambda r: upgrade(r, frames)
    with Client(server.host, token="sandpit_test") as c, c.attach("ex 1") as a:
        out, err = io.BytesIO(), io.BytesIO()
        assert a.run(stdout=out, stderr=err) == 5
        assert (out.getvalue(), err.getvalue()) == (b"out", b"err")
    req = server.requests[0]
    assert req.method == "GET"
    assert req.path == "/v1/execs/ex%201/attach"
    assert req.headers["authorization"] == "Bearer sandpit_test"
    assert req.headers["upgrade"].lower() == "websocket"
    assert req.headers["sec-websocket-version"] == "13"
    assert "origin" not in req.headers


def test_bad_handshake(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, b"", accept="bad")
    with Client(server.host) as c, pytest.raises(RequestError, match="not a valid WebSocket handshake"):
        c.attach("ex1")


def test_bad_frames(server: TestServer) -> None:
    cases: list[tuple[bytes, str]] = [
        (ws_frame(bytes([FRAME_EXIT]) + b'{"exit_code": "x"}'), "bad exit frame from the daemon"),
        (ws_frame(bytes([FRAME_STDOUT]) + b"x"), "the attach connection closed before the command exited"),
        (ws_frame(b"", length=MAX_FRAME + 2), f"larger than {MAX_FRAME + 1} bytes"),
    ]
    for frames, text in cases:
        server.handler = lambda r, f=frames: upgrade(r, f)  # type: ignore[misc]
        with Client(server.host) as c, c.attach("ex1") as a, pytest.raises(RequestError, match=text):
            a.run()


async def test_async_attach(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        ex = await c.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
        a = await c.attach(str(ex.id), cols=80, rows=24)
        async with a:
            out = io.BytesIO()
            assert await a.run(stdout=out) == 0
            assert out.getvalue() == b"hi\n"

        ex = await c.create_exec("sdk-claude", {"cmd": ["cat"]})

        async def stdin() -> AsyncIterator[bytes]:
            yield b"a"
            yield b"b"

        async with await c.attach(str(ex.id)) as a:
            out = io.BytesIO()
            assert await a.run(stdin=stdin(), stdout=out, close_stdin=True) == 0
            assert out.getvalue() == b"ab"

        ex = await c.create_exec("sdk-claude", {"cmd": ["cat"]})

        async def detach() -> AsyncIterator[bytes]:
            yield b"x" + DEFAULT_DETACH_KEYS

        async with await c.attach(str(ex.id)) as a:
            with anyio.fail_after(5), pytest.raises(DetachedError):
                await a.run(stdin=detach(), detach_keys=DEFAULT_DETACH_KEYS)


async def test_async_attach_with_no_await(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        ex = await c.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
        async with c.attach(str(ex.id)) as a:
            assert await a.recv() == (FRAME_STDOUT, b"hi\n")
        assert a._ws.closed
        # An error of the daemon comes from the start of the block.
        with pytest.raises(SandpitError):
            async with c.attach("no-such-exec"):
                pytest.fail("the block ran")
        # The call is a coroutine, for example for a task.
        ex = await c.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
        a = await asyncio.create_task(c.attach(str(ex.id)))
        await a.aclose()


async def test_async_resize_and_signal(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        ex = await c.create_exec("sdk-claude", {"cmd": ["wait-signal"]})
        async with await c.attach(str(ex.id)) as a:
            await a.resize(100, 40)
            await a.signal("SIGTERM")
            out = io.BytesIO()
            with anyio.fail_after(5):
                assert await a.run(stdout=out) == 130
            assert b"SIGTERM" in out.getvalue()


def test_resize_frame() -> None:
    assert encode_frame(FRAME_RESIZE, b'{"cols":80,"rows":24}')[0] == FRAME_RESIZE
