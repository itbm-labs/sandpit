"""Tests of dial_ssh: the byte stream to the SSH server of a sandbox."""

from __future__ import annotations

import os
import threading

import anyio
import pytest

from conftest import Fake, TestServer, upgrade, ws_frame
from sandpit_sdk import MAX_SSH_MESSAGE, AsyncClient, Client, RequestError, SandpitError

pytestmark = pytest.mark.anyio


def read_exactly(conn: object, n: int) -> bytes:
    data = bytearray()
    while len(data) < n:
        chunk = conn.recv(65536)  # type: ignore[attr-defined]
        assert chunk, "the stream ended early"
        data += chunk
    return bytes(data)


def test_echo(fake: Fake) -> None:
    # The fake sends each byte back. A large write goes in more than one
    # message, and recv returns at most bufsize bytes.
    with Client(fake.host) as c, c.dial_ssh("sdk-claude") as conn:
        conn.settimeout(10)
        assert conn.gettimeout() == 10
        assert conn.send(b"SSH-2.0-test\r\n") == 14
        assert read_exactly(conn, 14) == b"SSH-2.0-test\r\n"
        big = os.urandom(300 * 1024)
        writer = threading.Thread(target=conn.sendall, args=(big,))
        writer.start()
        first = conn.recv(10)
        assert 0 < len(first) <= 10
        rest = read_exactly(conn, len(big) - len(first))
        writer.join()
        assert first + rest == big


def test_recv_timeout(fake: Fake) -> None:
    with Client(fake.host) as c, c.dial_ssh("sdk-claude") as conn:
        conn.settimeout(0.1)
        with pytest.raises(TimeoutError):
            conn.recv(10)
        # The stream still works after a time-out.
        conn.settimeout(10)
        conn.sendall(b"x")
        assert conn.recv(10) == b"x"


def test_close(fake: Fake) -> None:
    with Client(fake.host) as c:
        conn = c.dial_ssh("sdk-claude")
        assert not conn.closed
        # close from another thread ends a recv that waits.
        threading.Timer(0.2, conn.close).start()
        conn.settimeout(10)
        assert conn.recv(10) == b""
        assert conn.closed
        conn.close()
        with pytest.raises(RequestError, match="the SSH connection is closed"):
            conn.sendall(b"x")


def test_errors(fake: Fake) -> None:
    with Client(fake.host) as c:
        with pytest.raises(SandpitError) as info:
            c.dial_ssh("no-such-sandbox")
        assert info.value.code == "not_found"
        # sdk-codex does not run.
        with pytest.raises(SandpitError) as info:
            c.dial_ssh("sdk-codex")
        assert info.value.code == "conflict"
        assert info.value.hint == "sandpit start sdk-codex"


def test_request_and_end_of_stream(server: TestServer) -> None:
    frames = (
        ws_frame(b"one")
        + ws_frame(b"text", opcode=0x1)  # a text message: dropped
        + ws_frame(b"")  # an empty message: not the end
        + ws_frame(b"two")
    )
    server.handler = lambda r: upgrade(r, frames)
    with Client(server.host, token="sandpit_test") as c, c.dial_ssh("box 1") as conn:
        conn.settimeout(10)
        assert read_exactly(conn, 6) == b"onetwo"
        # The server closed the connection: the end of the stream.
        assert conn.recv(10) == b""
        assert conn.recv(10) == b""
    req = server.requests[0]
    assert req.method == "GET"
    assert req.path == "/v1/sandboxes/box%201/ssh/connect"
    assert req.headers["authorization"] == "Bearer sandpit_test"
    assert req.headers["upgrade"].lower() == "websocket"
    assert "origin" not in req.headers


def test_message_too_large(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"", length=MAX_SSH_MESSAGE + 1))
    with Client(server.host) as c, c.dial_ssh("box") as conn:
        conn.settimeout(10)
        with pytest.raises(RequestError, match=f"larger than {MAX_SSH_MESSAGE} bytes"):
            conn.recv(10)
        # The error stays.
        with pytest.raises(RequestError):
            conn.recv(10)


async def test_async_echo(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        conn = await c.dial_ssh("sdk-claude")
        async with conn:
            await conn.send(b"hello")
            data = b""
            with anyio.fail_after(10):
                while len(data) < 5:
                    data += await conn.receive(3)
            assert data == b"hello"
            with pytest.raises(NotImplementedError):
                await conn.send_eof()
        with pytest.raises(anyio.ClosedResourceError):
            await conn.send(b"x")
        with pytest.raises(SandpitError) as info:
            await c.dial_ssh("sdk-codex")
        assert info.value.code == "conflict"


async def test_async_end_of_stream(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"abc"))
    async with AsyncClient(server.host) as c, await c.dial_ssh("box") as conn:
        with anyio.fail_after(10):
            assert await conn.receive() == b"abc"
            with pytest.raises(anyio.EndOfStream):
                await conn.receive()
