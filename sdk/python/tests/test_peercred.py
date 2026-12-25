"""Tests of the check of the process at the other end of the daemon socket."""

from __future__ import annotations

import os
import shutil
import socket
import subprocess
import sys
import tempfile
from collections.abc import Iterator
from pathlib import Path

import pytest

from conftest import TestServer, json_answer
from sandpit_sdk import (
    Client,
    ForeignDaemonError,
    PathEnv,
    SDKError,
    check_daemon_peer,
    peer_credentials,
)

pytestmark = pytest.mark.skipif(sys.platform not in ("linux", "darwin"), reason="the peer credentials of a Unix socket")

NOBODY = 65534

# A server that listens on a Unix socket, accepts one connection, and
# writes the number of bytes that it got before the end of the connection.
SERVER = """
import os, socket, sys
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.bind(sys.argv[1])
os.chmod(sys.argv[1], 0o666)
s.listen(1)
print("ready", flush=True)
c, _ = s.accept()
c.settimeout(10)
n = 0
try:
    while True:
        data = c.recv(65536)
        if not data:
            break
        n += len(data)
except OSError:
    pass
print(n, flush=True)
"""


def test_peer_credentials_of_a_socket_pair() -> None:
    a, b = socket.socketpair(socket.AF_UNIX, socket.SOCK_STREAM)
    with a, b:
        cred = peer_credentials(a)
        assert cred.uid == os.getuid()
        if sys.platform == "linux":
            assert cred.pid == os.getpid()
            assert cred.gid == os.getgid()
        check_daemon_peer(a)
        check_daemon_peer(a, os.getuid())


def test_peer_of_another_user() -> None:
    a, b = socket.socketpair(socket.AF_UNIX, socket.SOCK_STREAM)
    with a, b:
        own = os.getuid()
        if own == 0:
            # Root is always a valid daemon.
            check_daemon_peer(a, 12345)
            return
        with pytest.raises(ForeignDaemonError) as info:
            check_daemon_peer(a, own + 1)
        err = info.value
        assert err.uid == own
        assert str(err) == f"the process on the socket is another user (uid {own}, PID {err.pid}), not your daemon"


def test_connection_with_no_socket() -> None:
    with pytest.raises(SDKError, match="the connection has no socket"):
        check_daemon_peer(None)


@pytest.mark.parametrize("family", [socket.AF_INET, socket.AF_UNIX])
def test_socket_with_no_peer(family: int) -> None:
    with socket.socket(family, socket.SOCK_STREAM) as s, pytest.raises(SDKError) as info:
        check_daemon_peer(s)
    assert str(info.value).startswith("check the owner of the daemon socket: ")
    assert not isinstance(info.value, ForeignDaemonError)


def test_client_checks_the_peer(server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"status": "ok"})
    with Client(server.host, paths=PathEnv(uid=os.getuid())) as c:
        assert c.health().status == "ok"
    assert len(server.requests) == 1


@pytest.fixture
def nobody_server() -> Iterator[tuple[subprocess.Popen[str], str]]:
    if not hasattr(os, "getuid") or os.getuid() != 0:
        pytest.skip("the test starts a server of another user, so it runs as root")
    d = tempfile.mkdtemp(prefix="sdkpeer")
    os.chmod(d, 0o777)
    path = os.path.join(d, "d.sock")
    proc = subprocess.Popen(
        # The real interpreter: the other user cannot open the folder of a venv in /tmp.
        [os.path.realpath(sys.executable), "-I", "-c", SERVER, path],
        stdout=subprocess.PIPE,
        text=True,
        user=NOBODY,
        group=NOBODY,
        extra_groups=[],
        cwd="/",
    )
    try:
        assert proc.stdout is not None
        assert proc.stdout.readline().strip() == "ready"
        yield proc, path
    finally:
        proc.kill()
        proc.wait(timeout=5)
        if proc.stdout is not None:
            proc.stdout.close()
        shutil.rmtree(d, ignore_errors=True)


def test_client_refuses_a_daemon_of_another_user(nobody_server: tuple[subprocess.Popen[str], str]) -> None:
    proc, path = nobody_server
    # Root accepts a daemon of root only: uid 0 is this user.
    with Client(f"unix://{path}", token="sandpit_secret_token") as c, pytest.raises(ForeignDaemonError) as info:
        c.health()
    err = info.value
    assert err.uid == NOBODY
    assert err.pid == proc.pid
    assert str(err) == f"the process on the socket is another user (uid {NOBODY}, PID {proc.pid}), not your daemon"
    assert "sandpit_secret_token" not in str(err)
    # The client sent nothing to the socket.
    assert proc.stdout is not None
    assert proc.stdout.readline().strip() == "0"


@pytest.mark.anyio
async def test_async_client_refuses_a_daemon_of_another_user(
    nobody_server: tuple[subprocess.Popen[str], str],
) -> None:
    from sandpit_sdk import AsyncClient

    proc, path = nobody_server
    async with AsyncClient(f"unix://{path}", token="sandpit_secret_token") as c:
        with pytest.raises(ForeignDaemonError) as info:
            await c.health()
    assert info.value.uid == NOBODY
    assert proc.stdout is not None
    assert proc.stdout.readline().strip() == "0"


def test_socket_path_with_no_daemon(tmp_path: Path) -> None:
    from sandpit_sdk import UnreachableError

    with Client(f"unix://{tmp_path / 'none.sock'}") as c, pytest.raises(UnreachableError) as info:
        c.health()
    assert info.value.socket == str(tmp_path / "none.sock")
