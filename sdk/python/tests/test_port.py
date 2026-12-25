"""Tests of dial_port: the byte stream to a TCP port of a sandbox."""

from __future__ import annotations

import anyio
import pytest

from conftest import Fake, TestServer, upgrade, ws_frame
from sandpit_sdk import (
    MAX_PORT_MESSAGE,
    AsyncClient,
    AsyncPortConnection,
    Client,
    Code,
    PortConnection,
    Reason,
    RequestError,
    SandpitError,
)

pytestmark = pytest.mark.anyio

# The port of the fake daemon with an echo server. Each other port is closed.
ECHO_PORT = 7


def read_all(conn: PortConnection) -> bytes:
    data = bytearray()
    while chunk := conn.recv(65536):
        data += chunk
    return bytes(data)


def test_half_close(fake: Fake) -> None:
    payload = bytes(range(256)) * 4096
    with Client(fake.host) as c, c.dial_port("sdk-claude", ECHO_PORT) as conn:
        assert isinstance(conn, PortConnection)
        conn.settimeout(10)
        conn.sendall(b"")  # no data, and not the end of the data
        conn.sendall(b"hello")
        assert conn.recv(5) == b"hello"
        conn.sendall(payload[:100_000])
        conn.send_eof()
        conn.send_eof()
        assert read_all(conn) == payload[:100_000]
        assert conn.recv(10) == b""
        with pytest.raises(RequestError, match="send_eof"):
            conn.sendall(b"x")
    with pytest.raises(RequestError, match="the port connection is closed"):
        conn.send_eof()


def test_errors(fake: Fake) -> None:
    with Client(fake.host) as c:
        for sandbox, port, code, reason in (
            ("no-such-sandbox", ECHO_PORT, Code.NOT_FOUND, ""),
            ("sdk-codex", ECHO_PORT, Code.CONFLICT, ""),
            ("sdk-claude", 81, Code.CONFLICT, Reason.PORT_CLOSED),
        ):
            with pytest.raises(SandpitError) as info:
                c.dial_port(sandbox, port)
            assert info.value.code == code
            assert info.value.reason == reason
        for port in (0, -1, 65536):
            with pytest.raises(ValueError, match="1 to 65535"):
                c.dial_port("sdk-claude", port)


def test_request_and_end(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"data") + ws_frame(b""))
    with Client(server.host, token="sandpit_test") as c, c.dial_port("box 1", 3000) as conn:
        conn.settimeout(10)
        assert read_all(conn) == b"data"
    req = server.requests[0]
    assert req.method == "GET"
    assert req.path == "/v1/sandboxes/box%201/guest-ports/3000/connect"
    assert req.headers["authorization"] == "Bearer sandpit_test"


def test_reset(server: TestServer) -> None:
    # The connection ends with no end of the data: the data is not complete.
    server.handler = lambda r: upgrade(r, ws_frame(b"data"))
    with Client(server.host) as c, c.dial_port("box", 3000) as conn:
        conn.settimeout(10)
        assert conn.recv(10) == b"data"
        for _ in range(2):
            with pytest.raises(RequestError, match="was reset"):
                conn.recv(10)


def test_message_too_large(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"", length=MAX_PORT_MESSAGE + 1))
    with Client(server.host) as c, c.dial_port("box", 3000) as conn:
        conn.settimeout(10)
        with pytest.raises(RequestError, match=f"larger than {MAX_PORT_MESSAGE} bytes"):
            conn.recv(10)


async def test_async(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        conn = await c.dial_port("sdk-claude", ECHO_PORT)
        assert isinstance(conn, AsyncPortConnection)
        async with conn:
            await conn.send(b"hello")
            await conn.send_eof()
            data = b""
            with anyio.fail_after(10):
                with pytest.raises(anyio.EndOfStream):
                    while True:
                        data += await conn.receive(3)
                with pytest.raises(anyio.EndOfStream):
                    await conn.receive()
            assert data == b"hello"
            with pytest.raises(RequestError, match="send_eof"):
                await conn.send(b"x")
        with pytest.raises(anyio.ClosedResourceError):
            await conn.receive()
        with pytest.raises(SandpitError) as info:
            await c.dial_port("sdk-claude", 81)
        assert info.value.reason == Reason.PORT_CLOSED
        with pytest.raises(ValueError, match="1 to 65535"):
            await c.dial_port("sdk-claude", 0)


async def test_async_reset(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"data"))
    async with AsyncClient(server.host) as c, await c.dial_port("box", 3000) as conn:
        assert await conn.receive() == b"data"
        with pytest.raises(RequestError, match="was reset"):
            await conn.receive()
