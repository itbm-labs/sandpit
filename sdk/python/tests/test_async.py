"""Tests of AsyncClient against the fake daemon and the test server."""

from __future__ import annotations

import re
import sys
from collections.abc import AsyncIterator, Iterator
from pathlib import Path
from typing import Any

import anyio
import pytest

from conftest import DROP, Answer, Fake, Recorded, TestServer, error_text, json_answer, start_fake
from sandpit_sdk import (
    AsyncClient,
    HostError,
    RequestError,
    SandpitError,
    UnreachableError,
    is_browser_header,
    is_conflict,
    is_not_found,
)
from sandpit_sdk._generated.api.system import get_health

pytestmark = [
    pytest.mark.anyio,
    pytest.mark.skipif(sys.platform == "win32", reason="the fake daemon runs on Linux and macOS"),
]

OPERATION = {"id": "op-1", "kind": "sandbox.create", "state": "running", "created_at": "2026-01-01T00:00:00Z"}


@pytest.fixture(scope="module")
def async_fake() -> Iterator[Fake]:
    f = start_fake("--op-polls", "2")
    yield f
    f.stop()


def connect(host: str, **kw: Any) -> AsyncClient:
    return AsyncClient(host, poll_interval=(0.005, 0.02), **kw)


async def test_info_and_lists(async_fake: Fake) -> None:
    async with connect(async_fake.host) as sp:
        assert (await sp.health()).status
        assert (await sp.system_info()).version
        names = {s.name for s in await sp.list_sandboxes()}
        assert {"sdk-claude", "sdk-codex", "sdk-shell"} <= names
        sb = await sp.get_sandbox("sdk-claude")
        assert sb.state == "running"
        with pytest.raises(SandpitError) as info:
            await sp.get_sandbox("no-such-sandbox")
        assert is_not_found(info.value)
        assert info.value.status == 404


async def test_checkpoints_and_forks(async_fake: Fake) -> None:
    async with connect(async_fake.host) as sp:
        made = await sp.wait((await sp.create_checkpoint("sdk-codex", {"name": "good"})).id)
        assert made.kind == "checkpoint.create"
        assert made.checkpoint
        cp = made.checkpoint
        assert (await sp.get_checkpoint("sdk-codex", "latest")).id == cp.id
        diff = await sp.diff_checkpoint("sdk-codex", "good")
        assert (diff.from_, diff.to) == (cp.id, "current")
        restored = await sp.wait((await sp.restore_checkpoint("sdk-codex", "good", {"parts": ["disk"]})).id)
        assert restored.checkpoint
        assert restored.checkpoint.reason == "restore"
        assert [c.reason for c in await sp.list_checkpoints("sdk-codex")] == ["manual", "restore"]
        fork = await sp.wait((await sp.fork_sandbox("sdk-codex", {"name": "sdk-fork", "checkpoint": "good"})).id)
        assert fork.sandbox
        assert fork.sandbox.forked_from
        assert fork.sandbox.forked_from.checkpoint == cp.id
        await sp.wait((await sp.remove_sandbox("sdk-fork", force=True)).id)
        assert (await sp.remove_checkpoint("sdk-codex", "good")).id == cp.id
        with pytest.raises(SandpitError) as info:
            await sp.get_checkpoint("sdk-codex", "good")
        assert is_not_found(info.value)


async def test_create_and_wait(async_fake: Fake) -> None:
    async with connect(async_fake.host) as sp:
        op = await sp.create_sandbox({"agent": "shell", "mode": "mountless", "name": "sdk-async-1"})
        assert op.kind == "sandbox.create"
        seen: list[str] = []

        async def progress(o: Any) -> None:
            await anyio.sleep(0)
            seen.append(str(o.state))

        done = await sp.wait(op.id, on_progress=progress)
        assert done.state == "succeeded"
        assert seen[-1] == "succeeded"
        plain: list[str] = []
        op2 = await sp.create_sandbox({"agent": "shell", "mode": "mountless", "name": "sdk-async-2"})
        await sp.wait(op2.id, on_progress=lambda o: plain.append(str(o.state)))
        assert plain[-1] == "succeeded"
        assert (await sp.get_sandbox("sdk-async-2")).name == "sdk-async-2"


async def test_export_and_import(async_fake: Fake, tmp_path: Path) -> None:
    workspaces = [tmp_path / f"w{i}" for i in range(4)]
    for w in workspaces:
        w.mkdir()
    async with connect(async_fake.host) as sp:
        async with await sp.export_sandbox("sdk-codex") as s:
            bundle = await s.aread()
        assert len(bundle) > 1024
        op = await sp.import_sandbox(bundle, name="sdk-async-moved", workspace=str(workspaces[0]))
        assert (await sp.wait(op.id)).state == "succeeded"
        # The stream of an export goes straight into an import.
        async with await sp.export_sandbox("sdk-codex") as s:
            piped = await sp.import_sandbox(s.aiter_bytes(), name="sdk-async-moved-2", workspace=str(workspaces[1]))
        assert (await sp.wait(piped.id)).state == "succeeded"
        # A binary file is read in a worker thread.
        f = tmp_path / "bundle.tar"
        f.write_bytes(bundle)
        with f.open("rb") as fh:
            op3 = await sp.import_sandbox(fh, name="sdk-async-moved-3", workspace=str(workspaces[2]))
        assert (await sp.wait(op3.id)).state == "succeeded"
        # A sync iterable of bytes.
        parts = [bundle[i : i + 4096] for i in range(0, len(bundle), 4096)]
        op4 = await sp.import_sandbox(iter(parts), name="sdk-async-moved-4", workspace=str(workspaces[3]))
        assert (await sp.wait(op4.id)).state == "succeeded"
        assert (await sp.get_sandbox("sdk-async-moved-4")).workspace == str(workspaces[3])
        with pytest.raises(SandpitError) as info:
            await sp.export_sandbox("sdk-claude")
        assert is_conflict(info.value)
        with pytest.raises(TypeError):
            await sp.import_sandbox("text is not a tar stream")  # type: ignore[arg-type]


async def test_generated_client(async_fake: Fake) -> None:
    async with connect(async_fake.host) as sp:
        r = await get_health.asyncio_detailed(client=sp.raw)
        assert r.status_code == 200
        with pytest.raises(TypeError, match="use the asyncio functions"):
            get_health.sync_detailed(client=sp.raw)


async def test_unreachable_and_host_errors(tmp_path: Path) -> None:
    async with connect(f"unix://{tmp_path / 'none.sock'}") as sp:
        with pytest.raises(UnreachableError) as info:
            await sp.health()
    assert info.value.socket == str(tmp_path / "none.sock")
    with pytest.raises(ValueError, match="control character"):
        AsyncClient("ssh://user@server", ssh_command="ssh\x7f")
    with pytest.raises(HostError, match="client certificate"):
        AsyncClient("tcp://server:7443")


async def test_retry_with_the_same_key(server: TestServer) -> None:
    def handler(r: Recorded) -> Any:
        return DROP if len(server.requests) < 3 else json_answer(202, OPERATION)

    server.handler = handler
    async with connect(server.host, token="sandpit_test") as sp:
        op = await sp.create_sandbox({"agent": "shell"})
    assert op.id == "op-1"
    keys = {r.headers["idempotency-key"] for r in server.requests}
    assert len(server.requests) == 3
    assert len(keys) == 1
    assert re.fullmatch(r"[0-9a-f]{32}", keys.pop())


async def test_retry_stops(server: TestServer) -> None:
    server.handler = lambda r: DROP
    async with connect(server.host) as sp:
        with pytest.raises(RequestError, match="^request to the Sandpit daemon failed: "):
            await sp.start_sandbox("sb1")
        assert len(server.requests) == 3
        with pytest.raises(RequestError):
            await sp.get_sandbox("sb1")
        assert len(server.requests) == 4


async def test_dot_or_empty_path_part_is_refused(server: TestServer) -> None:
    async with connect(server.host) as sp:
        for id in ("..", ".", ""):
            with pytest.raises(ValueError, match="^a part of the request path is empty"):
                await sp.get_sandbox(id)
        with pytest.raises(ValueError, match="^a part of the request path is empty"):
            await sp.delete_mcp_login("global", ".")
        with pytest.raises(ValueError, match="^a part of the request path is empty"):
            await sp.request("GET", "/v1/sandboxes/../system/info")
        with pytest.raises(ValueError, match="^a part of the request path is empty"):
            await sp.stream("GET", "/v1/sandboxes/./x")
    assert server.requests == []


async def test_headers_and_origin(server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"status": "ok"})
    browser = {"Origin": "https://example.com", "Sec-Fetch-Site": "cross-site"}
    async with connect(server.host, token="sandpit_test") as sp:
        assert (await sp.health()).status == "ok"
        assert (await sp.request("GET", "/v1/system/health", headers=browser)).status_code == 200
        assert (await sp.http.get("/v1/system/health", headers=browser)).status_code == 200
        with pytest.raises(RequestError, match="not for the daemon"):
            await sp.http.get("http://example.com/v1/system/health")
        r = await sp.request("GET", "/v1/system/health", headers={"Authorization": "Bearer sandpit_other"})
        assert r.status_code == 200
        assert "sandpit_test" not in repr(sp)
    assert len(server.requests) == 4
    for r in server.requests[:3]:
        assert [k for k, _ in r.raw_headers if is_browser_header(k)] == []
        assert r.headers["authorization"] == "Bearer sandpit_test"
        assert r.headers["user-agent"].startswith("sandpit-py/")
    assert server.requests[3].headers["authorization"] == "Bearer sandpit_other"


async def test_limits_and_errors(server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"id": "x", "name": "y" * 5000})
    async with connect(server.host, max_response_bytes=1000) as sp:
        with pytest.raises(RequestError, match="^the answer of the daemon is larger than 1000 bytes$"):
            await sp.get_sandbox("x")
        r = await sp.request("GET", "/v1/sandboxes/x", max_response_bytes=None)
        assert len(r.content) > 5000
        stream = await sp.stream("GET", "/v1/sandboxes/x")
        async with stream:
            assert len(await stream.aread()) > 5000
        server.handler = lambda r: Answer(200, b"{not json secret-body", {"Content-Type": "application/json"})
        with pytest.raises(RequestError, match="not valid JSON") as info:
            await sp.get_sandbox("x")
        assert "secret-body" not in error_text(info.value)
        server.handler = lambda r: json_answer(500, {"code": "internal", "message": "y" * 200_000})
        with pytest.raises(SandpitError) as err:
            await sp.get_sandbox("x")
        assert len(err.value.message.encode()) < 300


async def test_patch_text(server: TestServer) -> None:
    patch = b"diff --git a/x b/x\n" * 100
    server.handler = lambda r: Answer(200, patch, {"Content-Type": "text/x-diff; charset=utf-8"})
    async with connect(server.host) as sp:
        assert await sp.sandbox_patch_text("x") == patch.decode()
        with pytest.raises(RequestError, match="^the patch is larger than 100 bytes$"):
            await sp.sandbox_patch_text("x", max_bytes=100)
        server.handler = lambda r: json_answer(409, {"code": "conflict", "message": "not in review mode"})
        with pytest.raises(SandpitError) as info:
            await sp.sandbox_patch("x")
        assert is_conflict(info.value)


async def test_failed_operation(server: TestServer) -> None:
    failed = {**OPERATION, "state": "failed", "error": {"code": "not_found", "message": "no such template"}}

    def handler(r: Recorded) -> Answer:
        return json_answer(200, OPERATION if len(server.requests) < 2 else failed)

    server.handler = handler
    async with connect(server.host) as sp:
        with pytest.raises(SandpitError) as info:
            await sp.wait("op-1")
    assert is_not_found(info.value)
    assert info.value.message == "no such template"
    assert info.value.operation is not None


async def test_async_iterable_body(server: TestServer) -> None:
    server.handler = lambda r: json_answer(202, {**OPERATION, "kind": "sandbox.import"})

    async def parts() -> AsyncIterator[bytes]:
        for i in range(3):
            await anyio.sleep(0)
            yield bytes([65 + i]) * 10

    async with connect(server.host) as sp:
        op = await sp.import_sandbox(parts(), name="n")
    assert op.kind == "sandbox.import"
    r = server.requests[0]
    assert r.body == b"A" * 10 + b"B" * 10 + b"C" * 10
    assert r.headers["content-type"] == "application/x-tar"
    assert "idempotency-key" not in r.headers
