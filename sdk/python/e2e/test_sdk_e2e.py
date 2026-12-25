"""End-to-end tests of the SDK against a real daemon.

Run them in sdk/python with "python -m pytest e2e". They use the daemon of
SANDPIT_HOST (and SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and
SANDPIT_SSH_COMMAND), and skip when SANDPIT_HOST is not set. With
SANDPIT_E2E_REQUIRE=1, a missing SANDPIT_HOST is a failure. The tests make
one mountless sandbox from SANDPIT_E2E_TEMPLATE (default alpine:3.22) and
remove it at the end.

python -m pytest with no folder runs only the tests in the tests folder, so
make sdk-test does not run these tests. test/e2e/sdk_test.go runs them
against a real sandpitd.
"""

from __future__ import annotations

import io
import os
import tarfile
import threading
import time
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path

import anyio
import pytest

import sandpit_sdk
from sandpit_sdk.models import Sandbox

HOST = os.environ.get("SANDPIT_HOST", "")
TEMPLATE = os.environ.get("SANDPIT_E2E_TEMPLATE") or "alpine:3.22"
EVENT_TIMEOUT = 60.0
"""The time limit for the state event of the new sandbox, in seconds."""
SSH_TIMEOUT = 60.0
"""The time limit for the first bytes of the SSH server, in seconds."""


def test_settings() -> None:
    """The tests have a daemon, or are allowed to skip."""
    if os.environ.get("SANDPIT_E2E_REQUIRE") == "1":
        assert HOST != "", "set SANDPIT_HOST to the daemon of the e2e tests"


@dataclass
class Daemon:
    """The client, the event stream and the sandbox of the tests."""

    client: sandpit_sdk.Client
    events: sandpit_sdk.EventStream
    name: str
    sandbox: str
    """The ID of the sandbox."""


@pytest.fixture(scope="module")
def daemon() -> Iterator[Daemon]:
    if HOST == "":
        pytest.skip("SANDPIT_HOST is not set")
    name = f"sdk-py-e2e-{os.getpid()}-{time.time_ns() // 1_000_000:x}"
    with sandpit_sdk.Client.from_env() as c:
        c.health()
        with c.events(types=["sandbox.state"]) as events:
            sandbox = name
            try:
                op = c.create_sandbox(
                    {"agent": "shell", "name": name, "mode": "mountless", "template": TEMPLATE, "start": True}
                )
                done = c.wait(op.id)
                sb = done.sandbox if isinstance(done.sandbox, Sandbox) else c.get_sandbox(name)
                sandbox = sb.id
                yield Daemon(c, events, name, sandbox)
            finally:
                # Remove the sandbox also when its start failed.
                try:
                    c.wait(c.remove_sandbox(sandbox, force=True).id)
                except sandpit_sdk.SandpitError as err:
                    if not sandpit_sdk.is_not_found(err):
                        raise


def test_state_event(daemon: Daemon) -> None:
    """The event stream has the state event of the new sandbox."""
    # The timer closes the stream, which stops the iteration.
    timer = threading.Timer(EVENT_TIMEOUT, daemon.events.close)
    timer.start()
    try:
        for ev in daemon.events:
            if ev.sandbox in (daemon.sandbox, daemon.name):
                assert ev.type_ == "sandbox.state"
                assert ev.seq > 0
                return
    finally:
        timer.cancel()
    pytest.fail(f"no state event of the new sandbox in {EVENT_TIMEOUT:.0f} seconds")


def test_exec_output(daemon: Daemon) -> None:
    """A command gives its output and its exit code."""
    x = daemon.client.create_exec(daemon.sandbox, {"cmd": ["sh", "-c", "echo out; echo err >&2; exit 3"]})
    out, err = io.BytesIO(), io.BytesIO()
    with daemon.client.attach(x.id) as s:
        assert s.run(stdout=out, stderr=err) == 3
    assert out.getvalue() == b"out\n"
    assert err.getvalue() == b"err\n"


def test_exec_input(daemon: Daemon) -> None:
    """A command gets the input of the client."""
    x = daemon.client.create_exec(daemon.sandbox, {"cmd": ["cat"], "stdin": True})
    out = io.BytesIO()
    with daemon.client.attach(x.id) as s:
        s.write(b"one\ntwo\n")
        s.close_stdin()
        assert s.run(stdout=out) == 0
    assert out.getvalue() == b"one\ntwo\n"


def test_copy(daemon: Daemon, tmp_path: Path) -> None:
    """A file goes to the sandbox and back."""
    data = b"hello from the Python SDK\n"
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as tf:
        info = tarfile.TarInfo("sdk-py-e2e.txt")
        info.size = len(data)
        info.mode = 0o644
        info.mtime = int(time.time())
        tf.addfile(info, io.BytesIO(data))
    daemon.client.copy_to(daemon.sandbox, "/tmp", buf.getvalue())
    with daemon.client.copy_from(daemon.sandbox, "/tmp/sdk-py-e2e.txt") as stream:
        sandpit_sdk.extract_tar(stream, tmp_path, rename="sdk-py-e2e.txt")
    assert (tmp_path / "sdk-py-e2e.txt").read_bytes() == data


def test_dial_ssh(daemon: Daemon) -> None:
    """The SSH stream reaches the SSH server of the sandbox."""
    with daemon.client.dial_ssh(daemon.sandbox) as conn:
        conn.settimeout(SSH_TIMEOUT)
        first = conn.recv(256)
    # The SSH server sends its version line first.
    assert first.startswith(b"SSH-2.0-")


def test_async_client(daemon: Daemon) -> None:
    """The async client reaches the same daemon and runs a command."""

    async def main() -> None:
        async with sandpit_sdk.AsyncClient.from_env() as c:
            sb = await c.get_sandbox(daemon.sandbox)
            assert sb.id == daemon.sandbox
            x = await c.create_exec(daemon.sandbox, {"cmd": ["echo", "async"]})
            out = io.BytesIO()
            s = await c.attach(x.id)
            try:
                assert await s.run(stdout=out) == 0
            finally:
                await s.aclose()
            assert out.getvalue() == b"async\n"

    anyio.run(main)
