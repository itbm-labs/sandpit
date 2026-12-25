"""Tests of sandbox_display and dial_display: the byte stream to the display of a sandbox."""

from __future__ import annotations

import threading
from collections.abc import Iterator

import anyio
import pytest

from conftest import Fake, TestServer, json_answer, start_fake, upgrade, ws_frame
from sandpit_sdk import (
    MAX_DISPLAY_MESSAGE,
    AsyncClient,
    AsyncDisplayConnection,
    Client,
    Code,
    DisplayConnection,
    Reason,
    RequestError,
    SandpitError,
)

pytestmark = pytest.mark.anyio


@pytest.fixture(scope="module")
def fake() -> Iterator[Fake]:
    """A fake daemon of its own: a display connection adds events, and other tests read the events of their fake."""
    f = start_fake()
    yield f
    f.stop()


def read_exactly(conn: DisplayConnection, n: int) -> bytes:
    data = bytearray()
    while len(data) < n:
        chunk = conn.recv(65536)
        assert chunk, "the stream ended early"
        data += chunk
    return bytes(data)


def test_sandbox_display(fake: Fake) -> None:
    with Client(fake.host) as c:
        d = c.sandbox_display("sdk-claude")
        assert d.enabled
        assert d.state == "ready"
        assert (d.width, d.height) == (1280, 800)
        off = c.sandbox_display("sdk-codex")
        assert not off.enabled
        assert off.state == "off"
        with pytest.raises(SandpitError) as info:
            c.sandbox_display("no-such-sandbox")
        assert info.value.code == Code.NOT_FOUND


def test_rfb_handshake(fake: Fake) -> None:
    # The fake VNC server of a sandbox with a display speaks RFB 3.8 with
    # the security type None.
    with Client(fake.host) as c, c.dial_display("sdk-claude") as conn:
        assert isinstance(conn, DisplayConnection)
        conn.settimeout(10)
        assert read_exactly(conn, 12) == b"RFB 003.008\n"
        conn.sendall(b"RFB 003.008\n")
        assert read_exactly(conn, 2) == bytes([1, 1])
        conn.sendall(bytes([1]))
        assert read_exactly(conn, 4) == bytes(4)


def test_close(fake: Fake) -> None:
    with Client(fake.host) as c:
        conn = c.dial_display("sdk-claude")
        threading.Timer(0.2, conn.close).start()
        conn.settimeout(10)
        assert read_exactly(conn, 12) == b"RFB 003.008\n"
        assert conn.recv(10) == b""
        assert conn.closed
        with pytest.raises(RequestError, match="the display connection is closed"):
            conn.sendall(b"x")


def test_errors(fake: Fake) -> None:
    with Client(fake.host) as c:
        with pytest.raises(SandpitError) as info:
            c.dial_display("no-such-sandbox")
        assert info.value.code == Code.NOT_FOUND
        # sdk-codex has no display.
        with pytest.raises(SandpitError) as info:
            c.dial_display("sdk-codex")
        assert info.value.code == Code.CONFLICT
        assert info.value.reason == Reason.DISPLAY_OFF


def test_too_many_viewers(server: TestServer) -> None:
    server.handler = lambda r: json_answer(
        429, {"code": "too_many_requests", "message": "sandbox box has 4 open display viewers, the limit"}
    )
    with Client(server.host) as c, pytest.raises(SandpitError) as info:
        c.dial_display("box")
    assert info.value.status == 429
    assert info.value.code == Code.TOO_MANY_REQUESTS


def test_request(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"RFB 003.008\n"))
    with Client(server.host, token="sandpit_test") as c, c.dial_display("box 1") as conn:
        conn.settimeout(10)
        assert read_exactly(conn, 12) == b"RFB 003.008\n"
        assert conn.recv(10) == b""
    req = server.requests[0]
    assert req.method == "GET"
    assert req.path == "/v1/sandboxes/box%201/display/connect"
    assert req.headers["authorization"] == "Bearer sandpit_test"
    assert req.headers["upgrade"].lower() == "websocket"


def test_message_too_large(server: TestServer) -> None:
    server.handler = lambda r: upgrade(r, ws_frame(b"", length=MAX_DISPLAY_MESSAGE + 1))
    with Client(server.host) as c, c.dial_display("box") as conn:
        conn.settimeout(10)
        with pytest.raises(RequestError, match=f"larger than {MAX_DISPLAY_MESSAGE} bytes"):
            conn.recv(10)


async def test_async(fake: Fake) -> None:
    async with AsyncClient(fake.host) as c:
        d = await c.sandbox_display("sdk-claude")
        assert d.enabled
        conn = await c.dial_display("sdk-claude")
        assert isinstance(conn, AsyncDisplayConnection)
        async with conn:
            data = b""
            with anyio.fail_after(10):
                while len(data) < 12:
                    data += await conn.receive(5)
            assert data == b"RFB 003.008\n"
            with pytest.raises(NotImplementedError, match="display stream"):
                await conn.send_eof()
        with pytest.raises(SandpitError) as info:
            await c.dial_display("sdk-codex")
        assert info.value.reason == Reason.DISPLAY_OFF
