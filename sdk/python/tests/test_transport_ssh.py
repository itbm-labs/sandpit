"""Tests of the ssh:// transport, with the ssh mode of the fake daemon.

The fake runs as ssh when its program name is ssh: it checks its
arguments, writes them to SANDPIT_SDK_FAKE_SSH_LOG, and connects its stdin
and stdout to the socket of --socket, as "sandpit system dial-stdio" does
on a server. SANDPIT_SDK_FAKE_SSH_MODE makes it fail as ssh fails.
"""

from __future__ import annotations

import io
import json
import os
import sys
import threading
import time
from collections.abc import Callable
from pathlib import Path

import anyio
import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

import sandpit_sdk.client
import sandpit_sdk.transport_ssh
from conftest import Fake, fake_path
from sandpit_sdk import (
    AsyncClient,
    Client,
    HostError,
    SandpitError,
    SSHError,
    UnreachableError,
    dial_stdio_args,
    format_host,
    parse_host,
)
from sandpit_sdk.transport_ssh import SSHDialer

pytestmark = [
    pytest.mark.anyio,
    pytest.mark.skipif(sys.platform == "win32", reason="the fake ssh program is a symbolic link"),
]


@pytest.fixture
def ssh_bin(tmp_path: Path) -> str:
    """A program named ssh: a link to the fake daemon."""
    d = tmp_path / "bin"
    d.mkdir()
    link = d / "ssh"
    link.symlink_to(fake_path())
    return str(link)


@pytest.fixture
def ssh_log(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    """The file where the fake ssh writes its arguments."""
    log = tmp_path / "ssh-args.log"
    monkeypatch.setenv("SANDPIT_SDK_FAKE_SSH_LOG", str(log))
    monkeypatch.delenv("SANDPIT_SDK_FAKE_SSH_MODE", raising=False)
    monkeypatch.delenv("SANDPIT_SDK_FAKE_SOCKET", raising=False)
    return log


def logged(log: Path) -> list[list[str]]:
    if not log.exists():
        return []
    return [json.loads(line) for line in log.read_text().splitlines()]


def ssh_host(fake: Fake, user: str = "sdk", port: str = "2222") -> str:
    return f"ssh://{user}@fakehost:{port}{fake.env['SANDPIT_SDK_FAKE_SOCKET']}"


def test_requests_go_through_ssh(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    host = ssh_host(fake)
    with Client(host, ssh_command=ssh_bin) as c:
        assert c.remote
        assert c.host == host
        assert [s.name for s in c.list_sandboxes()] == ["sdk-claude", "sdk-codex", "sdk-shell"]
        for _ in range(5):
            c.health()
    socket = fake.env["SANDPIT_SDK_FAKE_SOCKET"]
    want = ["-o", "BatchMode=yes", "-p", "2222", "--", "sdk@fakehost", "sandpit", "system", "dial-stdio"]
    want += ["--socket", socket]
    calls = logged(ssh_log)
    # The client keeps the connection: one ssh process for all calls.
    assert calls == [want]


def test_ssh_host_with_no_user_port_or_socket(
    fake: Fake, ssh_bin: str, ssh_log: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # With no --socket, dial-stdio uses the remote socket of the server:
    # the fake reads it from SANDPIT_SDK_FAKE_SOCKET.
    monkeypatch.setenv("SANDPIT_SDK_FAKE_SOCKET", fake.env["SANDPIT_SDK_FAKE_SOCKET"])
    with Client("ssh://fakehost", ssh_command=ssh_bin) as c:
        c.health()
    assert logged(ssh_log) == [["-o", "BatchMode=yes", "--", "fakehost", "sandpit", "system", "dial-stdio"]]


def test_the_token_goes_through_ssh(fakes: Callable[..., Fake], ssh_bin: str, ssh_log: Path) -> None:
    f = fakes("--require-token")
    with Client(ssh_host(f), ssh_command=ssh_bin, token=f.token) as c:
        c.health()
        c.list_sandboxes()
    with Client(ssh_host(f), ssh_command=ssh_bin) as c, pytest.raises(SandpitError) as info:
        c.list_sandboxes()
    assert info.value.code == "unauthenticated"


def test_from_env_reads_the_ssh_program(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    env = {"SANDPIT_HOST": ssh_host(fake), "SANDPIT_SSH_COMMAND": ssh_bin}
    with Client.from_env(env) as c:
        c.health()
    assert len(logged(ssh_log)) == 1
    # A keyword argument replaces the variable.
    with Client.from_env(env, ssh_command="/no/such/ssh") as c, pytest.raises(UnreachableError):
        c.health()


@pytest.mark.parametrize(
    ("mode", "code", "line", "hint"),
    [
        ("hostkey", 255, "Host key verification failed.", "accept its host key"),
        ("denied", 255, "sdk@fakehost: Permission denied (publickey).", "ssh-add"),
        ("resolve", 255, "ssh: Could not resolve hostname fakehost: Name or service not known", "host name"),
        ("notfound", 127, "bash: line 1: sandpit: command not found", "Install Sandpit on the server"),
        ("nodaemon", 1, "cannot connect to the Sandpit daemon on this server", ""),
    ],
)
def test_ssh_failures(
    fake: Fake, ssh_bin: str, ssh_log: Path, monkeypatch: pytest.MonkeyPatch, mode: str, code: int, line: str, hint: str
) -> None:
    monkeypatch.setenv("SANDPIT_SDK_FAKE_SSH_MODE", mode)
    host = ssh_host(fake)
    with Client(host, ssh_command=ssh_bin) as c, pytest.raises(UnreachableError) as info:
        c.health()
    err = info.value
    assert err.socket == host
    cause = err.__cause__
    assert isinstance(cause, SSHError)
    assert cause.exit_code == code
    assert str(cause).startswith(f"ssh exited with code {code}: {line}")
    assert str(err) == f"cannot connect to the Sandpit daemon at {host}: {cause}"
    if hint:
        assert hint in cause.hint
    else:
        assert cause.hint == ""
    # The text of the error has no control characters from ssh.
    assert "\r" not in str(err)


def test_ssh_program_that_does_not_start(fake: Fake, tmp_path: Path) -> None:
    host = ssh_host(fake)
    with Client(host, ssh_command=str(tmp_path / "no-ssh")) as c, pytest.raises(UnreachableError) as info:
        c.health()
    assert (
        str(info.value)
        == f"cannot connect to the Sandpit daemon at {host}: cannot start the ssh program: no such file or directory"
    )
    assert isinstance(info.value.__cause__, FileNotFoundError)


def test_ssh_program_is_one_path(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    # The SDK never splits the value or runs a shell: "ssh -v" is the name
    # of a program that does not exist.
    with Client(ssh_host(fake), ssh_command=f"{ssh_bin} -v") as c, pytest.raises(UnreachableError):
        c.health()
    assert logged(ssh_log) == []
    with pytest.raises(ValueError, match="too long"):
        Client("ssh://fakehost", ssh_command="x" * 5000)


def test_four_ssh_processes_at_most(fake: Fake, ssh_bin: str, ssh_log: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    # Make the wait for a free ssh process short.
    monkeypatch.setattr(sandpit_sdk.client, "SSH_SLOT_WAIT", 0.5)
    monkeypatch.setattr(sandpit_sdk.transport_ssh, "SSH_SLOT_WAIT", 0.5)
    with Client(ssh_host(fake), ssh_command=ssh_bin) as c:
        streams = [c.events() for _ in range(4)]
        try:
            with pytest.raises(UnreachableError) as info:
                c.health()
            assert "all 4 ssh connections of the client are in use" in str(info.value)
            streams.pop().close()
            c.health()
        finally:
            for s in streams:
                s.close()
    # The connection of a closed event stream cannot carry another request:
    # health starts a fifth ssh process, when the fourth slot is free.
    assert len(logged(ssh_log)) == 5


def test_concurrent_requests(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    errors: list[BaseException] = []
    with Client(ssh_host(fake), ssh_command=ssh_bin) as c:

        def work() -> None:
            try:
                for _ in range(5):
                    c.list_sandboxes()
            except BaseException as err:
                errors.append(err)

        threads = [threading.Thread(target=work) for _ in range(8)]
        for t in threads:
            t.start()
        for t in threads:
            t.join(60)
    assert errors == []
    assert 1 <= len(logged(ssh_log)) <= 8


def test_attach_and_ssh_go_through_ssh(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    # attach and dial_ssh upgrade the connection to a WebSocket over the
    # ssh process.
    with Client(ssh_host(fake), ssh_command=ssh_bin) as c:
        ex = c.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
        with c.attach(str(ex.id)) as a:
            out = io.BytesIO()
            assert a.run(stdout=out) == 0
            assert out.getvalue() == b"hi\n"
        with c.dial_ssh("sdk-claude") as conn:
            conn.settimeout(10)
            conn.sendall(b"SSH-2.0-test\r\n")
            got = b""
            while len(got) < 14:
                chunk = conn.recv(14 - len(got))
                assert chunk
                got += chunk
            assert got == b"SSH-2.0-test\r\n"
    assert logged(ssh_log)


async def test_async_attach_and_ssh_go_through_ssh(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    async with AsyncClient(ssh_host(fake), ssh_command=ssh_bin) as c:
        ex = await c.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
        async with await c.attach(str(ex.id)) as a:
            out = io.BytesIO()
            assert await a.run(stdout=out) == 0
            assert out.getvalue() == b"hi\n"
        async with await c.dial_ssh("sdk-claude") as conn:
            await conn.send(b"SSH-2.0-test\r\n")
            got = b""
            with anyio.fail_after(10):
                while len(got) < 14:
                    got += await conn.receive(14 - len(got))
            assert got == b"SSH-2.0-test\r\n"
    assert logged(ssh_log)


def _ssh_children(ssh_bin: str) -> list[int]:
    # The processes that run the fake ssh of this test.
    out = []
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            argv0 = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0")[0]
        except OSError:
            continue
        if argv0 == ssh_bin.encode():
            out.append(int(pid))
    return out


@pytest.mark.skipif(not Path("/proc/self/cmdline").exists(), reason="needs /proc")
def test_close_stops_the_ssh_processes(fake: Fake, ssh_bin: str, ssh_log: Path) -> None:
    c = Client(ssh_host(fake), ssh_command=ssh_bin)
    stream = c.events()
    c.health()
    assert _ssh_children(ssh_bin)
    stream.close()
    c.close()
    deadline = time.monotonic() + 10
    while _ssh_children(ssh_bin) and time.monotonic() < deadline:
        time.sleep(0.05)
    assert _ssh_children(ssh_bin) == []


async def test_async_client_over_ssh(fake: Fake, ssh_bin: str, ssh_log: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    async with AsyncClient(ssh_host(fake), ssh_command=ssh_bin) as c:
        assert [s.name for s in await c.list_sandboxes()] == ["sdk-claude", "sdk-codex", "sdk-shell"]
        await c.health()
    assert len(logged(ssh_log)) == 1
    monkeypatch.setenv("SANDPIT_SDK_FAKE_SSH_MODE", "denied")
    async with AsyncClient(ssh_host(fake), ssh_command=ssh_bin) as c:
        with pytest.raises(UnreachableError) as info:
            await c.health()
    assert isinstance(info.value.__cause__, SSHError)
    assert info.value.__cause__.exit_code == 255


async def test_async_ssh_program_that_does_not_start(fake: Fake, tmp_path: Path) -> None:
    async with AsyncClient(ssh_host(fake), ssh_command=str(tmp_path / "no-ssh")) as c:
        with pytest.raises(UnreachableError, match="cannot start the ssh program"):
            await c.health()


# The words of a host, with the characters that could make an option or
# change the meaning of a word.
_WORD = st.text(alphabet="ab-._@:/[]1 %+=,;$\\'\"`|&*?~#\n", max_size=20)


@settings(max_examples=500)
@given(_WORD, _WORD, st.sampled_from(["", ":22", ":2222", ":0", ":65536", ":-1", ":x"]), _WORD)
def test_ssh_argv_has_a_fixed_form(user: str, host: str, port: str, socket: str) -> None:
    for value in (f"ssh://{user}@{host}{port}{socket}", f"ssh://{host}{port}{socket}"):
        try:
            h = parse_host(value, platform="linux")
        except HostError:
            continue
        args = SSHDialer(h).args
        assert args == dial_stdio_args(h)
        assert args[:2] == ["-o", "BatchMode=yes"]
        rest = args[2:]
        if h.port:
            assert rest[:2] == ["-p", str(h.port)]
            assert 1 <= int(rest[1]) <= 65535
            rest = rest[2:]
        assert rest[0] == "--"
        dest = rest[1]
        assert dest == (f"{h.user}@{h.hostname}" if h.user else h.hostname)
        assert not dest.startswith("-")
        assert not h.user.startswith("-")
        assert not h.hostname.startswith("-")
        assert rest[2:5] == ["sandpit", "system", "dial-stdio"]
        if h.socket:
            assert rest[5:] == ["--socket", h.socket]
        else:
            assert rest[5:] == []
        # The normal form reads back to the same host and the same argv.
        h2 = parse_host(format_host(h), platform="linux")
        assert SSHDialer(h2).args == args


def test_dialer_refuses_a_host_that_is_not_ssh() -> None:
    with pytest.raises(HostError):
        SSHDialer(parse_host("tcp://server:7443", platform="linux"))
