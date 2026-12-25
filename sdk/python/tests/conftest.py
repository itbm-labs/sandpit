"""The fixtures of the tests: the fake daemon and a test server on a Unix socket.

make sdk-test gives the path of the fake daemon bin/sandpit-sdk-fake in the
variable SANDPIT_SDK_FAKE. A test server copies some rules of the daemon
that the fake does not have, for example the refusal of browser headers.
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import queue
import shutil
import socket
import socketserver
import struct
import subprocess
import sys
import tempfile
import threading
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from typing import Any

import pytest
from hypothesis import settings

# The tests write no example database, and have no time limit for each
# example: the computers of the CI can be slow.
settings.register_profile("sandpit", database=None, deadline=None)
settings.load_profile("sandpit")

ROOT = Path(__file__).resolve().parents[3]
"""The root folder of the repository."""

TS_TESTDATA = ROOT / "sdk" / "typescript" / "test" / "testdata"
"""The test vectors that the TypeScript SDK and this SDK share."""


@pytest.fixture
def anyio_backend() -> str:
    return "asyncio"


def fake_path() -> str:
    """Return the path of the fake daemon."""
    env = os.environ.get("SANDPIT_SDK_FAKE", "")
    if env:
        return env
    local = ROOT / "bin" / "sandpit-sdk-fake"
    if local.exists():
        return str(local)
    raise RuntimeError("the fake daemon is not there: run make sdk-fake, or set SANDPIT_SDK_FAKE")


@dataclass
class Fake:
    """A running fake daemon."""

    proc: subprocess.Popen[bytes]
    env: dict[str, str]
    """The lines NAME=VALUE that the fake wrote, for example SANDPIT_HOST."""
    token: str
    """The token of the fake, with --require-token or --tls."""

    @property
    def host(self) -> str:
        return self.env["SANDPIT_HOST"]

    def stop(self) -> None:
        if self.proc.stdin is not None:
            self.proc.stdin.close()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.terminate()
            self.proc.wait(timeout=5)
        if self.proc.stdout is not None:
            self.proc.stdout.close()


def start_fake(*args: str) -> Fake:
    """Start the fake daemon with args and wait for its SANDPIT_HOST line."""
    with tempfile.TemporaryFile() as errors:
        return _start_fake(args, errors)


def _start_fake(args: tuple[str, ...], errors: Any) -> Fake:
    proc = subprocess.Popen(
        [fake_path(), *args, "--stop-on-eof"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=errors,
    )
    lines: queue.Queue[bytes] = queue.Queue()

    def read() -> None:
        assert proc.stdout is not None
        for line in proc.stdout:
            lines.put(line)
            if line.startswith(b"SANDPIT_HOST="):
                return
        lines.put(b"")

    threading.Thread(target=read, daemon=True).start()
    env: dict[str, str] = {}
    while True:
        try:
            line = lines.get(timeout=20)
        except queue.Empty:
            proc.kill()
            raise RuntimeError("the fake did not start in time") from None
        if not line:
            proc.wait(timeout=5)
            errors.seek(0)
            raise RuntimeError(
                f"the fake stopped with code {proc.returncode}: {errors.read().decode(errors='replace')}"
            )
        name, _, value = line.decode().rstrip("\n").partition("=")
        env[name] = value
        if name == "SANDPIT_HOST":
            break
    token = ""
    if env.get("SANDPIT_TOKEN_FILE"):
        token = Path(env["SANDPIT_TOKEN_FILE"]).read_text().strip()
    return Fake(proc=proc, env=env, token=token)


@pytest.fixture(scope="session")
def fake() -> Iterator[Fake]:
    """A fake daemon on a Unix socket, with no token."""
    f = start_fake()
    yield f
    f.stop()


@pytest.fixture
def fakes() -> Iterator[Callable[..., Fake]]:
    """Start fake daemons with flags. The fixture stops them at the end of the test."""
    started: list[Fake] = []

    def start(*args: str) -> Fake:
        f = start_fake(*args)
        started.append(f)
        return f

    yield start
    for f in started:
        f.stop()


def error_text(err: BaseException) -> str:
    """Return the texts that a traceback of err shows, with no source lines."""
    out: list[str] = []
    seen: set[int] = set()
    e: BaseException | None = err
    while e is not None and id(e) not in seen:
        seen.add(id(e))
        out.append(f"{type(e).__name__}: {e!s} {e!r} {e.args!r}")
        e = e.__cause__ or (None if e.__suppress_context__ else e.__context__)
    return "\n".join(out)


DROP = object()
"""A handler result: close the connection with no answer."""


@dataclass
class Raw:
    """A handler result: write these bytes as the answer, then close the connection."""

    data: bytes
    wait: threading.Event | None = None
    """Keep the connection open until this event is set, for at most 20 seconds."""


@dataclass
class Recorded:
    """A request that the test server got."""

    method: str
    path: str
    query: str
    headers: dict[str, str]
    """The headers, with lower-case names. A repeated header has its last value."""
    raw_headers: list[tuple[str, str]]
    body: bytes

    def json(self) -> Any:
        return json.loads(self.body)


@dataclass
class Answer:
    """The answer of a handler of the test server."""

    status: int = 200
    body: bytes = b""
    headers: dict[str, str] = field(default_factory=dict)


def json_answer(status: int, value: Any) -> Answer:
    return Answer(status, json.dumps(value).encode(), {"Content-Type": "application/json"})


Handler = Callable[[Recorded], "Answer | Raw | object"]


def ws_frame(payload: bytes, opcode: int = 0x2, length: int | None = None) -> bytes:
    """A frame from the server: not masked."""
    n = len(payload) if length is None else length
    if n < 126:
        head = bytes([0x80 | opcode, n])
    elif n < 1 << 16:
        head = bytes([0x80 | opcode, 126]) + struct.pack("!H", n)
    else:
        head = bytes([0x80 | opcode, 127]) + struct.pack("!Q", n)
    return head + payload


def upgrade(r: Recorded, frames: bytes, accept: str | None = None) -> Raw:
    """A handler result: accept the WebSocket of r, send frames, and close the connection."""
    key = r.headers["sec-websocket-key"]
    if accept is None:
        accept = base64.b64encode(
            hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()
        ).decode()
    head = (
        "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
        f"Sec-WebSocket-Accept: {accept}\r\n\r\n"
    )
    return Raw(head.encode() + frames)


class TestServer:
    """An HTTP/1.1 server on a Unix socket that records each request."""

    __test__ = False

    def __init__(self) -> None:
        self.dir = tempfile.mkdtemp(prefix="spy")
        self.socket = os.path.join(self.dir, "d.sock")
        self.requests: list[Recorded] = []
        self.handler: Handler = lambda r: json_answer(200, {})
        server = self

        class RequestHandler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format: str, *args: Any) -> None:
                pass

            def _body(self) -> bytes:
                if self.headers.get("Transfer-Encoding", "").lower() == "chunked":
                    data = bytearray()
                    while True:
                        size = int(self.rfile.readline().split(b";")[0], 16)
                        if size == 0:
                            while self.rfile.readline() not in (b"\r\n", b"\n", b""):
                                pass
                            return bytes(data)
                        data += self.rfile.read(size)
                        self.rfile.readline()
                n = int(self.headers.get("Content-Length", "0") or "0")
                return self.rfile.read(n) if n else b""

            def _handle(self) -> None:
                path, _, query = self.path.partition("?")
                rec = Recorded(
                    method=self.command,
                    path=path,
                    query=query,
                    headers={k.lower(): v for k, v in self.headers.items()},
                    raw_headers=list(self.headers.items()),
                    body=self._body(),
                )
                server.requests.append(rec)
                result = server.handler(rec)
                if result is DROP:
                    self.close_connection = True
                    self.connection.shutdown(socket.SHUT_RDWR)
                    return
                if isinstance(result, Raw):
                    self.wfile.write(result.data)
                    self.wfile.flush()
                    if result.wait is not None:
                        result.wait.wait(20)
                    self.close_connection = True
                    self.connection.shutdown(socket.SHUT_RDWR)
                    return
                assert isinstance(result, Answer)
                self.send_response(result.status)
                for k, v in result.headers.items():
                    self.send_header(k, v)
                if result.status not in (204, 304):
                    self.send_header("Content-Length", str(len(result.body)))
                self.end_headers()
                if result.status not in (204, 304):
                    self.wfile.write(result.body)

            do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = _handle

        class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
            daemon_threads = True

            def handle_error(self, request: Any, client_address: Any) -> None:
                # A client that closes the connection before the end of a
                # long answer is not an error of the test server.
                err = sys.exc_info()[1]
                if not isinstance(err, (BrokenPipeError, ConnectionResetError)):
                    super().handle_error(request, client_address)

        self._server = Server(self.socket, RequestHandler)
        os.chmod(self.socket, 0o600)
        self._thread = threading.Thread(target=self._server.serve_forever, args=(0.02,), daemon=True)
        self._thread.start()

    @property
    def host(self) -> str:
        return f"unix://{self.socket}"

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()
        shutil.rmtree(self.dir, ignore_errors=True)


@pytest.fixture
def server() -> Iterator[TestServer]:
    """A test server on a Unix socket. Set its handler in the test."""
    if sys.platform == "win32":
        pytest.skip("the test server uses a Unix socket")
    s = TestServer()
    yield s
    s.close()
