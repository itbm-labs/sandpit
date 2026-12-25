"""Tests of Client against the fake daemon on a Unix socket."""

from __future__ import annotations

import io
import json
import tarfile
from collections.abc import Iterator
from pathlib import Path

import httpx2
import pytest

from conftest import Fake, start_fake
from sandpit_sdk import (
    Client,
    Code,
    HostError,
    Reason,
    SandpitError,
    TLSBundleError,
    TLSOptions,
    is_conflict,
    is_known,
    is_not_found,
)
from sandpit_sdk._generated.api.sandboxes import get_sandbox
from sandpit_sdk.models import Operation, Sandbox


@pytest.fixture(scope="module")
def fake_ops() -> Iterator[Fake]:
    """A fake daemon whose operations need 3 polls, with a waiting approval."""
    f = start_fake("--op-polls", "3", "--approval")
    yield f
    f.stop()


@pytest.fixture(scope="module")
def sp(fake_ops: Fake) -> Iterator[Client]:
    with Client(fake_ops.host, poll_interval=(0.005, 0.02)) as c:
        yield c


def tar_file(name: str, text: str) -> bytes:
    """Return a tar stream with one regular file."""
    buf = io.BytesIO()
    data = text.encode()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT) as t:
        info = tarfile.TarInfo(name)
        info.size = len(data)
        info.mode = 0o644
        t.addfile(info, io.BytesIO(data))
    return buf.getvalue()


def test_knows_the_host(fake_ops: Fake, sp: Client) -> None:
    assert fake_ops.host == f"unix://{fake_ops.env['SANDPIT_SDK_FAKE_SOCKET']}"
    assert sp.host == fake_ops.host
    assert sp.socket == fake_ops.env["SANDPIT_SDK_FAKE_SOCKET"]
    assert sp.base_url == "http://sandpitd"
    assert not sp.remote


def test_system_info_and_health(sp: Client) -> None:
    info = sp.system_info()
    assert info.version
    assert sp.health().status
    assert sp.disk_usage() is not None


def test_lists_and_gets_the_fixture_sandboxes(sp: Client) -> None:
    names = {s.name for s in sp.list_sandboxes()}
    assert {"sdk-claude", "sdk-codex", "sdk-shell"} <= names
    claude = sp.get_sandbox("sdk-claude")
    assert claude.id == "5d6b0c000001"
    assert claude.state == "running"
    by_id = sp.get_sandbox("5d6b0c000002")
    assert by_id.name == "sdk-codex"
    assert by_id.mode == "review"
    assert sp.get_sandbox("sdk-shell").state == "error"
    assert 3000 in [p.guest_port for p in sp.list_ports("sdk-claude")]


def test_not_found(sp: Client) -> None:
    with pytest.raises(SandpitError) as info:
        sp.get_sandbox("no-such-sandbox")
    e = info.value
    assert e.status == 404
    assert e.code == Code.NOT_FOUND
    assert is_not_found(e)
    assert not is_conflict(e)


def test_create_and_wait(sp: Client) -> None:
    op = sp.create_sandbox({"name": "sdk-new", "agent": "shell", "mode": "mountless"})
    assert op.kind == "sandbox.create"
    seen: list[Operation] = []
    done = sp.wait(op.id, on_progress=seen.append)
    assert done.state == "succeeded"
    assert isinstance(done.sandbox, Sandbox)
    assert done.sandbox.name == "sdk-new"
    assert seen
    assert seen[0].id == op.id
    assert sp.get_sandbox("sdk-new").name == "sdk-new"
    rm = sp.remove_sandbox("sdk-new", force=True)
    sp.wait(rm.id)
    with pytest.raises(SandpitError) as info:
        sp.get_sandbox("sdk-new")
    assert is_not_found(info.value)


def test_start_and_stop(sp: Client) -> None:
    sp.wait(sp.start_sandbox("sdk-codex").id)
    assert sp.get_sandbox("sdk-codex").state == "running"
    sp.wait(sp.stop_sandbox("sdk-codex", timeout=5).id)
    assert sp.get_sandbox("sdk-codex").state == "stopped"


def test_checkpoints_and_forks(sp: Client) -> None:
    made = sp.wait(sp.create_checkpoint("sdk-codex", {"name": "good"}).id)
    assert made.kind == "checkpoint.create"
    assert made.checkpoint
    cp = made.checkpoint
    assert sp.get_checkpoint("sdk-codex", "latest").id == cp.id
    diff = sp.diff_checkpoint("sdk-codex", "good")
    assert (diff.from_, diff.to) == (cp.id, "current")
    restored = sp.wait(sp.restore_checkpoint("sdk-codex", "good", {"parts": ["disk"]}).id)
    assert restored.checkpoint
    assert restored.checkpoint.reason == "restore"
    assert [c.reason for c in sp.list_checkpoints("sdk-codex")] == ["manual", "restore"]
    fork = sp.wait(sp.fork_sandbox("sdk-codex", {"name": "sdk-fork", "checkpoint": "good"}).id)
    assert fork.sandbox
    assert fork.sandbox.forked_from
    assert fork.sandbox.forked_from.checkpoint == cp.id
    sp.wait(sp.remove_sandbox("sdk-fork", force=True).id)
    assert sp.remove_checkpoint("sdk-codex", "good").id == cp.id
    with pytest.raises(SandpitError) as info:
        sp.get_checkpoint("sdk-codex", "good")
    assert is_not_found(info.value)


def test_update_and_restart(sp: Client) -> None:
    got = sp.update_sandbox("sdk-claude", {"resources": {"cpus": 3}, "restart_policy": "unless-stopped"})
    assert got.restart_policy == "unless-stopped"
    assert got.resources.cpus == 2
    assert got.to_dict()["pending"]["resources"]["cpus"] == 3
    op = sp.restart_sandbox("sdk-claude", timeout=5)
    assert op.kind == "sandbox.restart"
    sp.wait(op.id)
    got = sp.get_sandbox("sdk-claude")
    assert got.resources.cpus == 3
    assert "pending" not in got.to_dict()


def test_agents(sp: Client) -> None:
    text = "version: 1\nname: sdk-agent\nimage: acme/agent:1\ncommand: [agent]\npermission_flags: [--yes]\n"
    agent = sp.add_agent({"definition": text, "origin": "a test"})
    assert (agent.name, agent.source, agent.command) == ("sdk-agent", "user", ["agent", "--yes"])
    assert sp.agent("sdk-agent").definition == text
    assert {"claude", "shell", "sdk-agent"} <= {a.name for a in sp.list_agents()}
    with pytest.raises(SandpitError) as info:
        sp.add_agent({"definition": text})
    assert is_conflict(info.value)
    with pytest.raises(SandpitError) as info:
        sp.add_agent({"definition": "version: 1\nname: sdk-agent\ncomand: [x]\n", "replace": True})
    assert info.value.status == 400
    assert "3:1" in str(info.value)
    sp.remove_agent("sdk-agent")
    with pytest.raises(SandpitError) as info:
        sp.agent("sdk-agent")
    assert is_not_found(info.value)


def test_check_model(sp: Client) -> None:
    got = sp.check_model({"agent": "claude", "model": {"provider": "ollama"}, "list_only": True})
    assert [m.name for m in got.models or []] == ["coder:30b", "tiny:latest"]
    got = sp.check_model({"agent": "claude", "model": {"provider": "ollama", "name": "coder:30b"}})
    assert got.model
    assert (got.model.base_url, got.model.context_window) == ("http://localhost:11434", 65536)
    with pytest.raises(SandpitError) as info:
        sp.check_model({"agent": "claude", "model": {"provider": "vllm", "name": "coder"}})
    assert "does not answer" in str(info.value)


def test_command_session(sp: Client) -> None:
    ex = sp.create_exec("sdk-claude", {"cmd": ["echo", "hi"]})
    assert ex.id
    assert sp.get_exec(ex.id).id == ex.id


def test_agent_runs(sp: Client) -> None:
    assert "agent-run" in (sp.system_info().features or [])
    sp.wait(sp.start_sandbox("sdk-codex", start_agent=False).id)
    session = sp.create_exec("sdk-codex", {"agent": True, "resume": True, "tty": True})
    assert session.started
    with pytest.raises(SandpitError) as info:
        sp.create_exec("sdk-codex", {"agent": True, "agent_args": ["--model", "x"]})
    assert info.value.reason == Reason.AGENT_RUNNING
    task = sp.create_exec("sdk-codex", {"agent": True, "prompt": "fix the failing test"})
    assert task.id != session.id
    assert not task.tty
    sp.wait(sp.stop_sandbox("sdk-codex", timeout=5).id)


def test_templates_rules_log_and_secrets(sp: Client) -> None:
    refs = {t.ref for t in sp.list_templates()}
    assert {
        "ghcr.io/itbm-labs/sandpit/claude-code:1",
        "ghcr.io/itbm-labs/sandpit/codex:1",
        "ghcr.io/itbm-labs/sandpit/base:1",
    } <= refs
    assert {"r-user-1", "r-user-2"} <= {r.id for r in sp.list_policy_rules()}
    assert "r-sb-1" in {r.id for r in sp.list_policy_rules(sandbox="sdk-claude")}
    assert sp.policy_log(sandbox="sdk-claude")
    assert {"user/anthropic", "user/github"} <= {f"{s.scope}/{s.name}" for s in sp.list_secrets()}
    assert sp.get_policy() is not None


def test_add_and_remove_rule(sp: Client) -> None:
    r = sp.create_policy_rule({"decision": "allow", "kind": "network", "hosts": ["example.org"]})
    assert r.hosts == ["example.org"]
    sp.delete_policy_rules(id=r.id)
    assert r.id not in {x.id for x in sp.list_policy_rules()}


def test_secret_value_is_never_in_an_error(sp: Client) -> None:
    value = "sk-test-value-0123456789"
    s = sp.put_secret("global", "anthropic", value)
    assert s.name == "anthropic"
    assert value not in json.dumps(s.to_dict(), default=str)
    assert value not in repr(s)
    sp.delete_secret("global", "anthropic")
    with pytest.raises(SandpitError) as info:
        sp.put_secret("global", "no-such-service-x", value)
    assert value not in str(info.value)
    assert value not in repr(info.value)


def test_export_and_import(sp: Client, tmp_path: Path) -> None:
    workspace = tmp_path / "w1"
    workspace2 = tmp_path / "w2"
    workspace3 = tmp_path / "w3"
    for w in (workspace, workspace2, workspace3):
        w.mkdir()
    manifest = sp.export_manifest("sdk-codex")
    plan = sp.check_import({"manifest": manifest.to_dict(), "name": "sdk-moved", "workspace": str(workspace)})
    assert not plan.problems
    with sp.export_sandbox("sdk-codex") as s:
        bundle = s.read()
    assert len(bundle) > 1024
    op = sp.import_sandbox(bundle, name="sdk-moved", workspace=str(workspace))
    assert op.kind == "sandbox.import"
    assert sp.wait(op.id).state == "succeeded"
    assert sp.get_sandbox("sdk-moved").workspace == str(workspace)
    # The stream of an export goes straight into an import.
    with sp.export_sandbox("sdk-codex") as s:
        piped = sp.import_sandbox(s.iter_bytes(), name="sdk-moved-2", workspace=str(workspace2))
    assert sp.wait(piped.id).state == "succeeded"
    # A binary file also works.
    f = tmp_path / "bundle.tar"
    f.write_bytes(bundle)
    with f.open("rb") as fh:
        op3 = sp.import_sandbox(fh, name="sdk-moved-3", workspace=str(workspace3))
    assert sp.wait(op3.id).state == "succeeded"
    with pytest.raises(SandpitError) as info:
        sp.export_sandbox("sdk-claude")
    assert is_conflict(info.value)
    with pytest.raises(TypeError):
        sp.import_sandbox("text is not a tar stream")  # type: ignore[arg-type]


def test_import_template(sp: Client) -> None:
    manifest = json.dumps([{"Config": "c.json", "RepoTags": ["sdk-imported:1"], "Layers": []}])
    op = sp.import_template(tar_file("manifest.json", manifest), format="docker-archive")
    assert op.kind == "template.import"
    assert sp.wait(op.id).state == "succeeded"
    assert "docker.io/library/sdk-imported:1" in {t.ref for t in sp.list_templates()}
    with pytest.raises(SandpitError) as info:
        sp.import_template(bytes(1024), format="docker-archive")
    assert info.value.code == Code.INVALID


def test_prune_templates(sp: Client) -> None:
    result = sp.prune_templates(dry_run=True)
    assert result.templates == []
    assert result.freed_bytes >= 0


def test_agent_versions(sp: Client) -> None:
    agent = {a.name: a for a in sp.list_agents()}["claude"]
    assert agent.version_setting == "pinned"
    assert agent.version == agent.pinned_version
    op = sp.wait(sp.update_agent("claude", "9.8.7").id)
    assert op.kind == "agent.update"
    agent = {a.name: a for a in sp.list_agents(check=True)}["claude"]
    assert (agent.version, agent.version_setting, agent.template_ready) == ("9.8.7", "9.8.7", True)
    # With no version, the request asks for the newest version.
    sp.wait(sp.update_agent("codex").id)
    with pytest.raises(SandpitError) as info:
        sp.update_agent("shell")
    assert info.value.code == "invalid_argument"


def test_policy_log_ocsf(sp: Client) -> None:
    with sp.policy_log_ocsf(sandbox="sdk-claude", limit=2) as s:
        text = s.read().decode()
    lines = [line for line in text.split("\n") if line]
    assert 0 < len(lines) <= 2
    for line in lines:
        assert "class_uid" in json.loads(line)


def test_approvals(sp: Client) -> None:
    approvals = {a.id: a for a in sp.list_approvals()}
    assert "ap-sdk-1" in approvals
    # The fake gives the approval no state. The SDK keeps a value that is
    # not in the API contract, as the Go SDK does.
    state = approvals["ap-sdk-1"].state
    assert state == ""
    assert not is_known(state)
    a = sp.answer_approval("ap-sdk-1", {"decision": "deny", "scope": "once"})
    assert a.id == "ap-sdk-1"


def test_generated_client(sp: Client) -> None:
    got = get_sandbox.sync_detailed("sdk-claude", client=sp.raw)
    assert got.status_code == 200
    assert isinstance(got.parsed, Sandbox)
    assert got.parsed.name == "sdk-claude"
    missing = get_sandbox.sync_detailed("nope", client=sp.raw)
    assert missing.status_code == 404


def test_raw_request(sp: Client) -> None:
    res = sp.request("GET", "/v1/system/health")
    assert res.status_code == 200
    assert "status" in res.json()
    for bad in ["//evil.example/x", "v1/system/health", "http://evil.example/v1/system/health"]:
        with pytest.raises(ValueError):
            sp.request("GET", bad)
    with sp.stream("GET", "/v1/system/info") as s:
        assert s.response.status_code == 200
        assert b"version" in s.read()


def test_http_client_refuses_another_origin(sp: Client) -> None:
    with pytest.raises(Exception, match="not for the daemon"):
        sp.http.get("http://evil.example/v1/system/health")


def test_shows_no_token(fake_ops: Fake) -> None:
    with Client(fake_ops.host, token="sandpit_secretvalue") as c:
        assert "secretvalue" not in repr(c)
        assert "secretvalue" not in str(c)
        assert "secretvalue" not in repr(c.http._transport)
        assert "secretvalue" not in repr(vars(c))


def test_unknown_scheme() -> None:
    with pytest.raises(HostError):
        Client("http://server")


def test_ssh_host_checks_the_ssh_program() -> None:
    # An ssh:// host starts no ssh process before the first call.
    with Client("ssh://me@server") as c:
        assert c.remote
        assert c.host == "ssh://me@server"
    with pytest.raises(ValueError, match="control character"):
        Client("ssh://me@server", ssh_command="ssh\n-oProxyCommand=x")


def test_tcp_host_needs_a_client_certificate() -> None:
    with pytest.raises(HostError, match="client certificate"):
        Client("tcp://127.0.0.1:7443")


def test_both_tls_options() -> None:
    with pytest.raises(ValueError, match="not both"):
        Client("tcp://127.0.0.1:7443", tls_bundle="/x", tls=TLSOptions(cert="", key=""))


def test_bad_token_value_is_not_in_the_error() -> None:
    with pytest.raises(ValueError) as info:
        Client("unix:///tmp/none.sock", token="sandpit_bad value")
    assert "not allowed" in str(info.value)
    assert "bad value" not in str(info.value)
    with pytest.raises(ValueError, match="too long"):
        Client("unix:///tmp/none.sock", token="x" * 513)


def test_from_env() -> None:
    env = {"SANDPIT_HOST": "unix:///tmp/sandpit-test/x.sock", "SANDPIT_TOKEN": "  sandpit_x  "}
    with Client.from_env(env) as c:
        assert c.host == "unix:///tmp/sandpit-test/x.sock"
    with Client.from_env({"SANDPIT_HOST": "http://bad"}, host="/tmp/sandpit-test/y.sock") as d:
        assert d.socket == "/tmp/sandpit-test/y.sock"
    with pytest.raises(TLSBundleError):
        Client.from_env({"SANDPIT_HOST": "tcp://127.0.0.1:1", "SANDPIT_TLS_BUNDLE": "/no/such/bundle.json"})


def test_unreachable_socket(tmp_path: Path) -> None:
    from sandpit_sdk import UnreachableError

    sock = tmp_path / "none.sock"
    with Client(f"unix://{sock}") as c, pytest.raises(UnreachableError) as info:
        c.health()
    assert str(info.value) == f"cannot connect to the Sandpit daemon at {sock}: the socket does not exist"
    assert info.value.socket == str(sock)


def test_raw_generated_client_uses_the_transport(sp: Client) -> None:
    # The generated client sends its requests through the httpx2 client of
    # Client, so they go to the daemon with its rules.
    assert sp.raw.get_httpx_client() is sp.http
    assert isinstance(sp.http, httpx2.Client)
