"""Tests of each helper against a test server.

They check the method, the path, the query, the body, the headers and the
Idempotency-Key of each request, and that each operation of the API has a
helper or is a stream operation with its own tests.
"""

from __future__ import annotations

import contextlib
import importlib
import inspect
import json
import pkgutil
import re
import time
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field
from types import ModuleType
from typing import Any
from urllib.parse import parse_qsl

import pytest

from conftest import Answer, Fake, Recorded, TestServer, json_answer
from sandpit_sdk import Client, RequestError, SandpitError, __version__
from sandpit_sdk._generated import api

# The stream operations with their own tests: events (test_events.py),
# attach (test_attach.py), SSH (test_ssh.py), the display (test_display.py),
# the ports (test_port.py) and the logs (test_logs.py).
STREAM_OPERATIONS = {
    "attach_exec",
    "connect_sandbox_display",
    "connect_sandbox_port",
    "connect_sandbox_ssh",
    "get_events",
    "get_sandbox_logs",
}

# The operations that accept an Idempotency-Key, but whose helper sends none,
# as in the Go SDK: the answer has a secret value, or the body is a stream.
NO_KEY = {"create_token", "create_tls_client", "import_sandbox", "import_template"}

TAR = bytes([1, 2, 3, 4])


def operations() -> dict[str, ModuleType]:
    """Return the module of each generated operation, by operation name."""
    out: dict[str, ModuleType] = {}
    for tag in pkgutil.iter_modules(api.__path__):
        pkg = importlib.import_module(f"{api.__name__}.{tag.name}")
        for op in pkgutil.iter_modules(pkg.__path__):
            out[op.name] = importlib.import_module(f"{pkg.__name__}.{op.name}")
    return out


OPERATIONS = operations()


def method_of(op: str) -> str:
    m = re.search(r'"method": "([a-z]+)"', inspect.getsource(OPERATIONS[op]._get_kwargs))
    assert m, op
    return m.group(1).upper()


def takes_key(op: str) -> bool:
    return "idempotency_key" in inspect.signature(OPERATIONS[op]._get_kwargs).parameters


@dataclass
class Case:
    op: str
    status: int
    call: Callable[[Client], Any]
    path: str
    query: list[tuple[str, str]] | None = None
    body: Any = None
    extra: dict[str, Any] = field(default_factory=dict)


def read_all(stream: Any) -> bytes:
    with stream as s:
        data: bytes = s.read()
    return data


MANIFEST: dict[str, Any] = {}

CASES = [
    Case(
        "list_sandboxes",
        200,
        lambda s: s.list_sandboxes(agent="claude", label=["a=b", "c=d"]),
        "/v1/sandboxes",
        [("agent", "claude"), ("label", "a=b"), ("label", "c=d")],
    ),
    Case("get_sandbox", 200, lambda s: s.get_sandbox("a b/c"), "/v1/sandboxes/a%20b%2Fc"),
    Case(
        "create_sandbox", 202, lambda s: s.create_sandbox({"agent": "shell"}), "/v1/sandboxes", body={"agent": "shell"}
    ),
    Case("start_sandbox", 202, lambda s: s.start_sandbox("sb1"), "/v1/sandboxes/sb1/start"),
    Case("stop_sandbox", 202, lambda s: s.stop_sandbox("sb1", timeout=7), "/v1/sandboxes/sb1/stop", [("timeout", "7")]),
    Case(
        "restart_sandbox",
        202,
        lambda s: s.restart_sandbox("sb1", timeout=7),
        "/v1/sandboxes/sb1/restart",
        [("timeout", "7")],
    ),
    Case(
        "update_sandbox",
        200,
        lambda s: s.update_sandbox("sb1", {"resources": {"cpus": 4}, "remove_env": ["A"]}),
        "/v1/sandboxes/sb1",
        body={"resources": {"cpus": 4}, "remove_env": ["A"]},
    ),
    Case(
        "delete_sandbox",
        202,
        lambda s: s.remove_sandbox("sb1", force=True, worktree=True),
        "/v1/sandboxes/sb1",
        [("force", "true"), ("worktree", "true")],
    ),
    Case("check_sandbox_clone", 200, lambda s: s.check_sandbox_clone("sb1"), "/v1/sandboxes/sb1/clone/check"),
    Case("recreate_sandbox", 202, lambda s: s.recreate_sandbox("sb1", {}), "/v1/sandboxes/sb1/recreate", body={}),
    Case(
        "renew_lease", 204, lambda s: s.renew_lease("sb1", "abc"), "/v1/sandboxes/sb1/lease", body={"lease_id": "abc"}
    ),
    Case(
        "release_builder",
        202,
        lambda s: s.release_builder("sb1", "abc", keep=True),
        "/v1/sandboxes/sb1/release",
        body={"lease_id": "abc", "keep": True},
    ),
    Case("get_sandbox_kit", 200, lambda s: s.sandbox_kit("sb1"), "/v1/sandboxes/sb1/kit"),
    Case(
        "get_sandbox_mcp", 200, lambda s: s.sandbox_mcp("sb1", tools=True), "/v1/sandboxes/sb1/mcp", [("tools", "true")]
    ),
    Case("get_sandbox_ssh", 200, lambda s: s.sandbox_ssh("sb1"), "/v1/sandboxes/sb1/ssh"),
    Case("get_sandbox_display", 200, lambda s: s.sandbox_display("sb1"), "/v1/sandboxes/sb1/display"),
    Case("get_sandbox_export_manifest", 200, lambda s: s.export_manifest("sb1"), "/v1/sandboxes/sb1/export/manifest"),
    Case(
        "export_sandbox",
        200,
        lambda s: read_all(s.export_sandbox("sb 1", template=False, disk="disk-image")),
        "/v1/sandboxes/sb%201/export",
        [("template", "false"), ("disk", "disk-image")],
    ),
    Case(
        "get_files",
        200,
        lambda s: read_all(s.copy_from("sb 1", "/home/me/a b", follow_links=True)),
        "/v1/sandboxes/sb%201/files",
        [("path", "/home/me/a b"), ("follow_links", "true")],
    ),
    Case(
        "put_files",
        204,
        lambda s: s.copy_to("sb1", "/home/me", TAR),
        "/v1/sandboxes/sb1/files",
        [("path", "/home/me")],
    ),
    Case(
        "import_sandbox",
        202,
        lambda s: s.import_sandbox(
            TAR,
            name="n",
            workspace="/w",
            backend="gvisor",
            drop_mounts=True,
            start=True,
            allow_sensitive_folders=True,
        ),
        "/v1/sandboxes/import",
        [
            ("name", "n"),
            ("workspace", "/w"),
            ("drop_mounts", "true"),
            ("allow_sensitive_folders", "true"),
            ("backend", "gvisor"),
            ("start", "true"),
        ],
    ),
    Case(
        "check_sandbox_import",
        200,
        lambda s: s.check_import({"manifest": MANIFEST}),
        "/v1/sandboxes/import/check",
    ),
    Case(
        "create_exec",
        201,
        lambda s: s.create_exec("sb1", {"cmd": ["true"]}),
        "/v1/sandboxes/sb1/exec",
        body={"cmd": ["true"]},
    ),
    Case("get_exec", 200, lambda s: s.get_exec("ex1"), "/v1/execs/ex1"),
    Case("list_ports", 200, lambda s: s.list_ports("sb1"), "/v1/sandboxes/sb1/ports"),
    Case(
        "publish_port",
        201,
        lambda s: s.publish_port("sb1", {"guest_port": 80, "host_port": 8080}),
        "/v1/sandboxes/sb1/ports",
        body={"guest_port": 80, "host_port": 8080},
    ),
    Case(
        "unpublish_port",
        204,
        lambda s: s.unpublish_port("sb1", 8080, host_ip="::1"),
        "/v1/sandboxes/sb1/ports",
        [("host_port", "8080"), ("host_ip", "::1")],
    ),
    Case(
        "get_sandbox_diff",
        200,
        lambda s: s.sandbox_diff("sb1", paths=["a", "b c"], stat=True, git=True, ignored=True),
        "/v1/sandboxes/sb1/diff",
        [("path", "a"), ("path", "b c"), ("stat", "true"), ("git", "true"), ("ignored", "true")],
    ),
    Case(
        "get_sandbox_patch",
        200,
        lambda s: s.sandbox_patch_text("sb1", paths=["a"], context=5, binary=True, ignored=True),
        "/v1/sandboxes/sb1/diff/patch",
        [("path", "a"), ("context", "5"), ("binary", "true"), ("ignored", "true")],
    ),
    Case(
        "post_sandbox_patch",
        200,
        lambda s: s.sandbox_patch_text("sb1", expect=[{"path": "a", "sha256": "x"}], context=1, binary=True),
        "/v1/sandboxes/sb1/diff/patch",
        body={"expect": [{"path": "a", "sha256": "x"}], "context": 1, "binary": True},
    ),
    Case(
        "apply_sandbox_changes",
        200,
        lambda s: s.apply_sandbox_changes("sb1", {"all": True}),
        "/v1/sandboxes/sb1/apply",
        body={"all": True},
    ),
    Case("list_checkpoints", 200, lambda s: s.list_checkpoints("sb1"), "/v1/sandboxes/sb1/checkpoints"),
    Case("get_checkpoint", 200, lambda s: s.get_checkpoint("sb1", "a b"), "/v1/sandboxes/sb1/checkpoints/a%20b"),
    Case(
        "create_checkpoint",
        202,
        lambda s: s.create_checkpoint("sb1", {"name": "good", "parts": ["disk"]}),
        "/v1/sandboxes/sb1/checkpoints",
        body={"name": "good", "parts": ["disk"]},
    ),
    Case(
        "restore_checkpoint",
        202,
        lambda s: s.restore_checkpoint("sb1", "latest"),
        "/v1/sandboxes/sb1/checkpoints/latest/restore",
        body={},
    ),
    Case(
        "delete_checkpoint",
        200,
        lambda s: s.remove_checkpoint("sb1", "good"),
        "/v1/sandboxes/sb1/checkpoints/good",
    ),
    Case(
        "diff_checkpoint",
        200,
        lambda s: s.diff_checkpoint("sb1", "good", to="latest", parts=["disk", "workspace"], patch=True),
        "/v1/sandboxes/sb1/checkpoints/good/diff",
        [("to", "latest"), ("parts", "disk"), ("parts", "workspace"), ("patch", "true")],
    ),
    Case(
        "fork_sandbox",
        202,
        lambda s: s.fork_sandbox("sb1", {"name": "two", "worktree": "try"}),
        "/v1/sandboxes/sb1/fork",
        body={"name": "two", "worktree": "try"},
    ),
    Case(
        "create_sandbox_branch",
        202,
        lambda s: s.create_branch("sb1", {"branch": "fix"}),
        "/v1/sandboxes/sb1/branch",
        body={"branch": "fix"},
    ),
    Case("list_tasks", 200, lambda s: s.list_tasks(), "/v1/tasks"),
    Case("get_task", 200, lambda s: s.get_task("a b"), "/v1/tasks/a%20b"),
    Case(
        "create_task",
        201,
        lambda s: s.create_task({"prompt": "p", "count": 2, "sandbox": {"agent": "claude"}}),
        "/v1/tasks",
        body={"prompt": "p", "count": 2, "sandbox": {"agent": "claude"}},
    ),
    Case("stop_task", 200, lambda s: s.stop_task("t1", attempt=2), "/v1/tasks/t1/stop", [("attempt", "2")]),
    Case("delete_task", 204, lambda s: s.remove_task("t1", force=True), "/v1/tasks/t1", [("force", "true")]),
    Case(
        "pick_task_attempt",
        200,
        lambda s: s.pick_task_attempt("t1", 2, {"branch": "fix"}),
        "/v1/tasks/t1/attempts/2/pick",
        body={"branch": "fix"},
    ),
    Case(
        "get_task_log",
        200,
        lambda s: read_all(s.task_log("a b", 2, check=True, offset=10)),
        "/v1/tasks/a%20b/attempts/2/log",
        [("check", "true"), ("offset", "10")],
    ),
    Case(
        "get_task_diff",
        200,
        lambda s: read_all(s.task_diff("t1", 2, to=3)),
        "/v1/tasks/t1/attempts/2/diff",
        [("to", "3")],
    ),
    Case("get_operation", 200, lambda s: s.get_operation("op1"), "/v1/operations/op1"),
    Case("cancel_operation", 202, lambda s: s.cancel_operation("op1"), "/v1/operations/op1"),
    Case(
        "submit_operation_code",
        200,
        lambda s: s.submit_operation_code("op1", "c0de"),
        "/v1/operations/op1/code",
        body={"code": "c0de"},
    ),
    Case("get_policy", 200, lambda s: s.get_policy(), "/v1/policy"),
    Case(
        "update_policy",
        200,
        lambda s: s.update_policy({"preset": "standard"}),
        "/v1/policy",
        body={"preset": "standard"},
    ),
    Case(
        "list_policy_rules", 200, lambda s: s.list_policy_rules(sandbox="sb1"), "/v1/policy/rules", [("sandbox", "sb1")]
    ),
    Case(
        "create_policy_rule",
        201,
        lambda s: s.create_policy_rule({"decision": "allow", "kind": "network", "hosts": ["x.test"]}),
        "/v1/policy/rules",
        body={"decision": "allow", "kind": "network", "hosts": ["x.test"]},
    ),
    Case("delete_policy_rules", 204, lambda s: s.delete_policy_rules(id="r1"), "/v1/policy/rules", [("id", "r1")]),
    Case(
        "check_policy",
        200,
        lambda s: s.check_policy({"host": "x.test"}),
        "/v1/policy/check",
        body={"host": "x.test"},
    ),
    Case(
        "get_policy_log_ocsf",
        200,
        lambda s: read_all(s.policy_log_ocsf(sandbox="sb1", decision="deny", limit=2)),
        "/v1/policy/log/ocsf",
        [("sandbox", "sb1"), ("decision", "deny"), ("limit", "2")],
    ),
    Case(
        "get_policy_log",
        200,
        lambda s: s.policy_log(limit=3, host="*.x.test", rule="r1"),
        "/v1/policy/log",
        [("host", "*.x.test"), ("rule", "r1"), ("limit", "3")],
    ),
    Case("list_policy_groups", 200, lambda s: s.policy_groups(), "/v1/policy/groups"),
    Case(
        "list_policy_connections",
        200,
        lambda s: s.policy_connections(sandbox="sb1"),
        "/v1/policy/connections",
        [("sandbox", "sb1")],
    ),
    Case("list_secrets", 200, lambda s: s.list_secrets(), "/v1/secrets"),
    Case(
        "put_secret",
        200,
        lambda s: s.put_secret("global", "anthropic", "v1"),
        "/v1/secrets/global/anthropic",
        body={"value": "v1"},
    ),
    Case(
        "verify_secret",
        200,
        lambda s: s.verify_secret("account_work", "github"),
        "/v1/secrets/account_work/github/verify",
    ),
    Case("delete_secret", 204, lambda s: s.delete_secret("global", "anthropic"), "/v1/secrets/global/anthropic"),
    Case(
        "start_secret_login",
        202,
        lambda s: s.start_secret_login("global", "github", {"method": "device"}),
        "/v1/secrets/global/github/login",
    ),
    Case(
        "put_secret_helper",
        200,
        lambda s: s.set_secret_helper("global", "x", {"helper": "h", "key": "k"}),
        "/v1/secrets/global/x/helper",
        body={"helper": "h", "key": "k"},
    ),
    Case("list_secret_helpers", 200, lambda s: s.secret_helpers(), "/v1/secret-helpers"),
    Case("list_secret_helper_keys", 200, lambda s: s.secret_helper_keys("h1"), "/v1/secret-helpers/h1/keys"),
    Case("list_services", 200, lambda s: s.list_services(), "/v1/services"),
    Case("list_approvals", 200, lambda s: s.list_approvals(), "/v1/approvals"),
    Case(
        "answer_approval",
        200,
        lambda s: s.answer_approval("ap1", {"decision": "allow", "scope": "once"}),
        "/v1/approvals/ap1",
        body={"decision": "allow", "scope": "once"},
    ),
    Case("list_agents", 200, lambda s: s.list_agents(check=True), "/v1/agents", [("check", "true")]),
    Case(
        "update_agent",
        202,
        lambda s: s.update_agent("a/b", "1.2.3"),
        "/v1/agents/a%2Fb/update",
        body={"version": "1.2.3"},
    ),
    Case("list_templates", 200, lambda s: s.list_templates(), "/v1/templates"),
    Case(
        "pull_template",
        202,
        lambda s: s.pull_template("ghcr.io/x/y:1"),
        "/v1/templates/pull",
        body={"ref": "ghcr.io/x/y:1"},
    ),
    Case(
        "import_template",
        202,
        lambda s: s.import_template(TAR, format="oci-layout", tag="t:1"),
        "/v1/templates/import",
        [("format", "oci-layout"), ("tag", "t:1")],
    ),
    Case(
        "save_template",
        202,
        lambda s: s.save_template({"sandbox": "sb1", "ref": "t:1"}),
        "/v1/templates/save",
        body={"sandbox": "sb1", "ref": "t:1"},
    ),
    Case(
        "export_template",
        200,
        lambda s: read_all(s.export_template("ghcr.io/x/y:1")),
        "/v1/templates/ghcr.io%2Fx%2Fy%3A1/archive",
    ),
    Case(
        "push_template",
        202,
        lambda s: s.push_template("t:1", "ghcr.io/x/y:1"),
        "/v1/templates/push",
        body={"template": "t:1", "destination": "ghcr.io/x/y:1"},
    ),
    Case("delete_template", 204, lambda s: s.delete_template("t1"), "/v1/templates/t1"),
    Case(
        "prune_templates",
        200,
        lambda s: s.prune_templates(all=True, dry_run=True),
        "/v1/templates/prune",
        body={"all": True, "dry_run": True},
    ),
    Case("get_system_info", 200, lambda s: s.system_info(), "/v1/system/info"),
    Case("get_health", 200, lambda s: s.health(), "/v1/system/health"),
    Case("get_disk_usage", 200, lambda s: s.disk_usage(), "/v1/system/df"),
    Case(
        "get_daemon_profile",
        200,
        lambda s: read_all(s.daemon_profile("cpu", seconds=5)),
        "/v1/system/profile",
        [("kind", "cpu"), ("seconds", "5")],
    ),
    Case("clear_build_cache", 200, lambda s: s.clear_build_cache(), "/v1/system/build-cache"),
    Case("clear_mirror", 200, lambda s: s.clear_mirror(), "/v1/system/mirror"),
    Case("get_daemon_settings", 200, lambda s: s.daemon_settings(), "/v1/system/settings"),
    Case(
        "update_daemon_settings",
        200,
        lambda s: s.update_daemon_settings({"backend": "gvisor"}),
        "/v1/system/settings",
        body={"backend": "gvisor"},
    ),
    Case("list_settings", 200, lambda s: s.settings(), "/v1/system/settings/keys"),
    Case(
        "change_settings",
        200,
        lambda s: s.change_settings({"unset": ["docker"]}),
        "/v1/system/settings/keys",
        body={"unset": ["docker"]},
    ),
    Case(
        "set_log_level",
        200,
        lambda s: s.set_log_level("debug"),
        "/v1/system/log-level",
        body={"level": "debug"},
    ),
    Case("reload_daemon", 200, lambda s: s.reload_daemon(), "/v1/system/reload"),
    Case("shutdown_daemon", 202, lambda s: s.shutdown_daemon(), "/v1/system/shutdown"),
    Case("get_remote_access", 200, lambda s: s.remote_access(), "/v1/system/remote"),
    Case(
        "create_tls_client",
        201,
        lambda s: s.create_tls_client({"name": "laptop", "scope": "read"}),
        "/v1/system/remote/tls-clients",
        body={"name": "laptop", "scope": "read"},
    ),
    Case("list_event_sinks", 200, lambda s: s.event_sinks(), "/v1/system/sinks"),
    Case(
        "put_event_sink_credential",
        204,
        lambda s: s.put_event_sink_credential("otlp", {"headers": {"x": "v"}}),
        "/v1/system/sinks/otlp/credential",
    ),
    Case("list_driver_plugins", 200, lambda s: s.driver_plugins(), "/v1/system/plugins"),
    Case("list_skills", 200, lambda s: s.list_skills(), "/v1/skills"),
    Case(
        "add_skill",
        200,
        lambda s: s.add_skill(
            TAR, source="/s", scope="project", workspace="/w", agents=["claude", "codex"], replace=True
        ),
        "/v1/skills",
        [
            ("source", "/s"),
            ("scope", "project"),
            ("workspace", "/w"),
            ("agents", "claude,codex"),
            ("replace", "true"),
        ],
    ),
    Case(
        "delete_skill",
        204,
        lambda s: s.remove_skill("pdf", scope="project", workspace="/w"),
        "/v1/skills/pdf",
        [("scope", "project"), ("workspace", "/w")],
    ),
    Case("get_agent", 200, lambda s: s.agent("claude"), "/v1/agents/claude"),
    Case(
        "add_agent",
        201,
        lambda s: s.add_agent({"definition": "version: 1", "replace": True}),
        "/v1/agents",
        body={"definition": "version: 1", "replace": True},
    ),
    Case("remove_agent", 204, lambda s: s.remove_agent("mine"), "/v1/agents/mine"),
    Case(
        "check_model",
        200,
        lambda s: s.check_model({"agent": "claude", "model": {"provider": "ollama"}, "list_only": True}),
        "/v1/models/check",
        body={"agent": "claude", "model": {"provider": "ollama"}, "list_only": True},
    ),
    Case("list_kits", 200, lambda s: s.list_kits(), "/v1/kits"),
    Case("pull_kit", 202, lambda s: s.pull_kit("ghcr.io/x/kit:1"), "/v1/kits/pull", body={"ref": "ghcr.io/x/kit:1"}),
    Case(
        "inspect_kit",
        200,
        lambda s: s.inspect_kit({"kits": [{"ref": "k"}]}),
        "/v1/kits/inspect",
        body={"kits": [{"ref": "k"}]},
    ),
    Case("remove_kit", 204, lambda s: s.remove_kit("k1"), "/v1/kits/k1"),
    Case("list_kit_grants", 200, lambda s: s.list_kit_grants(), "/v1/kits/grants"),
    Case(
        "put_kit_grant",
        200,
        lambda s: s.put_kit_grant({"kits": [{"ref": "k"}]}),
        "/v1/kits/grants",
        body={"kits": [{"ref": "k"}]},
    ),
    Case("delete_kit_grant", 204, lambda s: s.delete_kit_grant("g1"), "/v1/kits/grants/g1"),
    Case("list_host_mounts", 200, lambda s: s.list_host_mounts(ref="k"), "/v1/kits/host-mounts", [("ref", "k")]),
    Case("remove_host_mount", 204, lambda s: s.remove_host_mount("m1"), "/v1/kits/host-mounts/m1"),
    Case("list_volumes", 200, lambda s: s.list_volumes(sandbox="sb1"), "/v1/volumes", [("sandbox", "sb1")]),
    Case("list_package_caches", 200, lambda s: s.list_package_caches(), "/v1/caches"),
    Case("remove_package_cache", 204, lambda s: s.remove_package_cache("npm-1"), "/v1/caches/npm-1"),
    Case("remove_volume", 204, lambda s: s.remove_volume("v1", sandbox="sb1"), "/v1/volumes/v1", [("sandbox", "sb1")]),
    Case(
        "list_history",
        200,
        lambda s: s.list_history(workspace="/w", agent="claude"),
        "/v1/history",
        [("workspace", "/w"), ("agent", "claude")],
    ),
    Case("remove_history", 204, lambda s: s.remove_history("h1"), "/v1/history/h1"),
    Case(
        "get_history_transcript",
        200,
        lambda s: read_all(s.history_transcript("h 1")),
        "/v1/history/h%201/transcript",
    ),
    Case("get_history_files", 200, lambda s: read_all(s.history_files("h1")), "/v1/history/h1/files"),
    Case(
        "restore_history",
        204,
        lambda s: s.restore_history("h1", "sb1"),
        "/v1/history/h1/restore",
        body={"sandbox": "sb1"},
    ),
    Case(
        "get_usage",
        200,
        lambda s: s.usage(by="model", sandbox="sb1"),
        "/v1/usage",
        [("by", "model"), ("sandbox", "sb1")],
    ),
    Case("get_sandbox_budget", 200, lambda s: s.sandbox_budget("sb1"), "/v1/sandboxes/sb1/budget"),
    Case(
        "put_sandbox_budget",
        200,
        lambda s: s.put_sandbox_budget("sb1", {"tokens": 1000, "action": "block"}),
        "/v1/sandboxes/sb1/budget",
        body={"tokens": 1000, "action": "block"},
    ),
    Case("delete_sandbox_budget", 200, lambda s: s.delete_sandbox_budget("sb1"), "/v1/sandboxes/sb1/budget"),
    Case("check_sandbox_guards", 200, lambda s: s.check_sandbox_guards("sb1"), "/v1/sandboxes/sb1/guard/check"),
    Case(
        "list_guard_alerts",
        200,
        lambda s: s.list_guard_alerts(sandbox="sb1", closed=True),
        "/v1/guard/alerts",
        [("sandbox", "sb1"), ("closed", "true")],
    ),
    Case("get_guard_alert", 200, lambda s: s.guard_alert("g-1"), "/v1/guard/alerts/g-1"),
    Case("restore_guard_alert", 200, lambda s: s.restore_guard_alert("g-1"), "/v1/guard/alerts/g-1/restore"),
    Case("accept_guard_alert", 200, lambda s: s.accept_guard_alert("g-1"), "/v1/guard/alerts/g-1/accept"),
    Case("delete_guard_alert", 204, lambda s: s.delete_guard_alert("g-1"), "/v1/guard/alerts/g-1"),
    Case("list_tokens", 200, lambda s: s.list_tokens(), "/v1/tokens"),
    Case(
        "create_token",
        201,
        lambda s: s.create_token({"name": "ci", "scope": "read"}),
        "/v1/tokens",
        body={"name": "ci", "scope": "read"},
    ),
    Case("delete_token", 204, lambda s: s.delete_token("ci"), "/v1/tokens/ci"),
    Case(
        "list_mcp_servers", 200, lambda s: s.list_mcp_servers(scope="global"), "/v1/mcp/servers", [("scope", "global")]
    ),
    Case("get_mcp_server", 200, lambda s: s.mcp_server("global", "gh"), "/v1/mcp/servers/global/gh"),
    Case(
        "put_mcp_server",
        200,
        lambda s: s.put_mcp_server("global", "gh", {"transport": "http"}),
        "/v1/mcp/servers/global/gh",
        body={"transport": "http"},
    ),
    Case("delete_mcp_server", 204, lambda s: s.delete_mcp_server("global", "gh"), "/v1/mcp/servers/global/gh"),
    Case(
        "approve_mcp_server", 200, lambda s: s.approve_mcp_server("global", "gh"), "/v1/mcp/servers/global/gh/approve"
    ),
    Case(
        "start_mcp_login",
        202,
        lambda s: s.start_mcp_login("global", "gh", {"method": "browser"}),
        "/v1/mcp/servers/global/gh/login",
    ),
    Case("delete_mcp_login", 204, lambda s: s.delete_mcp_login("global", "gh"), "/v1/mcp/servers/global/gh/login"),
    Case("get_org_policy", 200, lambda s: s.org_policy(), "/v1/policy/org"),
    Case("reload_org_policy", 200, lambda s: s.reload_org_policy(), "/v1/policy/org/reload"),
]


@pytest.fixture(scope="module")
def manifest(fake: Fake) -> None:
    with Client(fake.host) as c:
        MANIFEST.update(c.export_manifest("sdk-codex").to_dict())


class Status:
    value = 200


@pytest.fixture
def sp(server: TestServer, manifest: None) -> Iterator[Client]:
    status = Status()

    def handler(r: Recorded) -> Answer:
        if status.value == 204:
            return Answer(204)
        if "/diff/patch" in r.path:
            return Answer(status.value, b"diff --git a/a b/a\n", {"Content-Type": "text/x-diff; charset=utf-8"})
        return json_answer(status.value, {"items": [], "freed_bytes": 1})

    server.handler = handler
    with Client(server.host, token="sandpit_test") as c:
        c.status = status  # type: ignore[attr-defined]
        yield c


def test_cases_cover_each_operation() -> None:
    covered = [c.op for c in CASES]
    assert len(set(covered)) == len(covered)
    for op in OPERATIONS:
        assert op in covered or op in STREAM_OPERATIONS, f"operation {op} has no helper"
    for op in STREAM_OPERATIONS:
        assert op not in covered
        assert op in OPERATIONS
    assert len(OPERATIONS) == len(CASES) + len(STREAM_OPERATIONS)


@pytest.mark.parametrize("case", CASES, ids=[c.op for c in CASES])
def test_helper_request(case: Case, sp: Client, server: TestServer) -> None:
    sp.status.value = case.status  # type: ignore[attr-defined]
    before = len(server.requests)
    try:
        case.call(sp)
    except RequestError as err:
        # The test server gives the same body to each call, so some answers
        # are not models of the API.
        assert str(err) == "the answer of the daemon does not match the API of this SDK"
    assert len(server.requests) == before + 1
    req = server.requests[before]
    assert req.method == method_of(case.op)
    assert req.path == case.path
    if case.query is not None:
        assert sorted(parse_qsl(req.query, keep_blank_values=True)) == sorted(case.query)
    if case.body is not None:
        assert req.json() == case.body
    assert req.headers["authorization"] == "Bearer sandpit_test"
    assert req.headers["user-agent"] == f"sandpit-py/{__version__}"
    key = req.headers.get("idempotency-key")
    if takes_key(case.op) and case.op not in NO_KEY:
        assert key is not None
        assert re.fullmatch(r"[0-9a-f]{32}", key)
    else:
        assert key is None


def test_custom_secret_with_and_without_the_value(sp: Client, server: TestServer) -> None:
    sp.status.value = 200  # type: ignore[attr-defined]
    before = len(server.requests)
    # The answer of the test server is not a complete secret.
    for call in (
        lambda: sp.put_custom_secret("global", "x", "v1", {"hosts": ["*.example.com"], "places": ["header"]}),
        lambda: sp.redefine_custom_secret("global", "x", {"places": ["body"]}),
    ):
        with contextlib.suppress(RequestError):
            call()
    got = server.requests[before:]
    assert [(r.method, r.path) for r in got] == [("PUT", "/v1/secrets/global/x")] * 2
    assert [json.loads(r.body) for r in got] == [
        {"value": "v1", "custom": {"hosts": ["*.example.com"], "places": ["header"]}},
        {"value": "", "keep_value": True, "custom": {"places": ["body"]}},
    ]


def test_tar_stream_with_its_content_type(sp: Client, server: TestServer) -> None:
    sp.status.value = 202  # type: ignore[attr-defined]
    before = len(server.requests)
    with pytest.raises(RequestError):
        sp.import_sandbox(iter([b"part one ", b"part two"]))
    req = server.requests[before]
    assert req.path == "/v1/sandboxes/import"
    assert req.headers["content-type"] == "application/x-tar"
    assert req.body == b"part one part two"
    with pytest.raises(RequestError):
        sp.import_template(iter([b"image"]), format="docker-archive")
    assert server.requests[before + 1].path == "/v1/templates/import"
    assert server.requests[before + 1].query == "format=docker-archive"
    assert server.requests[before + 1].body == b"image"


def test_policy_log_ocsf_asks_for_json_lines(sp: Client, server: TestServer) -> None:
    before = len(server.requests)
    read_all(sp.policy_log_ocsf())
    assert server.requests[before].path == "/v1/policy/log/ocsf"
    assert server.requests[before].headers["accept"] == "application/x-ndjson"


def test_unknown_template_format_sends_no_request(sp: Client, server: TestServer) -> None:
    before = len(server.requests)
    with pytest.raises(ValueError) as info:
        sp.import_template(TAR, format="tar\n")
    assert str(info.value) == 'the template import format must be docker-archive or oci-layout, not "tar\\n"'
    assert len(server.requests) == before


def test_error_of_a_stream_operation(sp: Client) -> None:
    sp.status.value = 409  # type: ignore[attr-defined]
    for call in (
        lambda: sp.export_sandbox("sb1"),
        lambda: sp.import_sandbox(TAR),
        lambda: sp.policy_log_ocsf(),
        lambda: sp.sandbox_patch("sb1"),
        lambda: sp.copy_from("sb1", "/x"),
        lambda: sp.copy_to("sb1", "/x", TAR),
        lambda: sp.stat("sb1", "/x"),
    ):
        with pytest.raises(SandpitError) as info:
            call()
        assert info.value.status == 409


def test_idempotency_key_of_the_caller(sp: Client, server: TestServer) -> None:
    sp.status.value = 202  # type: ignore[attr-defined]
    before = len(server.requests)
    with pytest.raises(RequestError):
        sp.start_sandbox("sb1", idempotency_key="my-key-1")
    assert server.requests[before].headers["idempotency-key"] == "my-key-1"


def test_start_agent(sp: Client, server: TestServer) -> None:
    # The default sends no start_agent: an old daemon does not know it.
    sp.status.value = 202  # type: ignore[attr-defined]
    before = len(server.requests)
    for agent in (None, False):
        with pytest.raises(RequestError):
            sp.start_sandbox("sb1", start_agent=agent)
    assert [r.query for r in server.requests[before:]] == ["", "start_agent=false"]


def test_model_objects_send_no_new_fields(sp: Client, server: TestServer) -> None:
    # An old daemon refuses a field that it does not know, so an object sends
    # a new field only when the caller sets it.
    from sandpit_sdk.models import ExecCreate, SandboxCreate

    sp.status.value = 202  # type: ignore[attr-defined]
    before = len(server.requests)
    with pytest.raises(RequestError):
        sp.create_sandbox(SandboxCreate(agent="shell"))
    sp.status.value = 201  # type: ignore[attr-defined]
    with pytest.raises(RequestError):
        sp.create_exec("sb1", ExecCreate(cmd=["true"]))
    sent = [set(json.loads(r.body)) for r in server.requests[before:]]
    assert not sent[0] & {"start_agent", "allow_sensitive_folders", "agent_config"}
    assert not sent[1] & {"agent_args", "resume", "prompt", "headless"}


def test_model_objects_and_bad_mappings(sp: Client, server: TestServer) -> None:
    from sandpit_sdk.models import SandboxCreate

    sp.status.value = 202  # type: ignore[attr-defined]
    before = len(server.requests)
    with pytest.raises(RequestError):
        sp.create_sandbox(SandboxCreate(agent="codex"))
    assert json.loads(server.requests[before].body)["agent"] == "codex"
    with pytest.raises(ValueError, match="has no field 'agent'"):
        sp.create_sandbox({"name": "x"})
    with pytest.raises(ValueError, match="KitGrantRequest value has a field of the wrong type") as info:
        sp.put_kit_grant({"kits": ["secret-kit-name"]})
    assert "secret-kit-name" not in str(info.value)
    with pytest.raises(TypeError, match="SandboxCreate"):
        sp.create_sandbox(["agent"])  # type: ignore[arg-type]
    assert len(server.requests) == before + 1


def test_profile_read_timeout(server: TestServer) -> None:
    # The daemon sends nothing while it records a CPU profile, so the time of
    # the profile adds to the read timeout of the client.
    def handler(_: Recorded) -> Answer:
        time.sleep(0.6)
        return Answer(200, b"profile", {"Content-Type": "application/octet-stream"})

    server.handler = handler
    with Client(server.host, timeout=0.3) as c:
        assert read_all(c.daemon_profile("cpu", seconds=5)) == b"profile"
        with pytest.raises(RequestError):
            c.disk_usage()
