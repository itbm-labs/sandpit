"""Tests of the host values: parse_host, format_host and the ssh arguments.

The vectors come from the Go SDK: a test ran parseHost of pkg/client on
Linux for each input and wrote the result. The TypeScript SDK uses the same
file. This SDK must give the same host, the same ssh arguments and the same
error text.
"""

from __future__ import annotations

import contextlib
import json
import re
from typing import Any

import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

from conftest import TS_TESTDATA
from sandpit_sdk import (
    DaemonHost,
    HostError,
    dial_stdio_args,
    format_host,
    is_remote_host,
    parse_host,
    parse_pipe_host,
    ssh_args,
    ssh_command_args,
)

VECTORS: list[dict[str, Any]] = json.loads((TS_TESTDATA / "host-vectors.json").read_text())


def test_vectors_are_there() -> None:
    assert len(VECTORS) > 500
    assert len([v for v in VECTORS if v["ok"]]) > 100


def _result(value: str) -> dict[str, Any]:
    try:
        h = parse_host(value, platform="linux")
    except HostError as err:
        return {"ok": False, "err": str(err)}
    return {
        "ok": True,
        "kind": h.kind,
        "socket": h.socket,
        "user": h.user,
        "hostname": h.hostname,
        "port": h.port,
        "string": format_host(h),
        "args": dial_stdio_args(h) if h.kind == "ssh" else None,
    }


def _want(v: dict[str, Any]) -> dict[str, Any]:
    if not v["ok"]:
        return {"ok": False, "err": v["err"]}
    return {
        "ok": True,
        "kind": v["kind"],
        "socket": v.get("socket", ""),
        "user": v.get("user", ""),
        "hostname": v.get("hostname", ""),
        "port": v.get("port", ""),
        "string": v["string"],
        "args": v.get("args"),
    }


def test_same_result_as_go() -> None:
    bad = []
    for v in VECTORS:
        got, want = _result(v["in"]), _want(v)
        if got != want:
            bad.append(f"{v['in']!r}: got {got}, want {want}")
    assert bad == []


@pytest.mark.parametrize("host", ["ssh://me:hunter2@server", "tcp://me:hunter2@server:7443", "ftp://me:hunter2@server"])
def test_no_password_in_error(host: str) -> None:
    with pytest.raises(HostError) as info:
        parse_host(host, platform="linux")
    assert "hunter2" not in str(info.value)


def test_unknown_scheme() -> None:
    with pytest.raises(HostError) as info:
        parse_host("http://server", platform="linux")
    assert info.value.unknown_scheme
    with pytest.raises(HostError) as info:
        parse_host("ssh://-x", platform="linux")
    assert not info.value.unknown_scheme
    assert isinstance(info.value, ValueError)


def test_empty_host() -> None:
    with pytest.raises(HostError, match="resolve_host"):
        parse_host("  ")


def test_named_pipe_only_on_windows() -> None:
    h = parse_host("npipe:////./pipe/sandpitd-test", platform="win32")
    assert h == DaemonHost("local", socket="\\\\.\\pipe\\sandpitd-test")
    assert format_host(h) == "npipe:////./pipe/sandpitd-test"
    assert parse_host("npipe://./pipe/x", platform="win32").socket == "\\\\.\\pipe\\x"
    with pytest.raises(HostError, match="only on Windows"):
        parse_host("npipe:////./pipe/x", platform="linux")
    for bad in ["npipe:////server/pipe/x", "npipe:////./pipe/", "npipe:////./pipe/a\\b", "npipe:////./pipe/a/b"]:
        with pytest.raises(HostError):
            parse_host(bad, platform="win32")
    with pytest.raises(HostError):
        parse_pipe_host("npipe:////./pipe/" + "x" * 300)


_WORD = st.text(alphabet="ab-._@:/[]1 %+=,;$\\", max_size=24)
_SAFE_SOCKET = re.compile(r"^[A-Za-z0-9._/+,:=@-]*$")


@settings(max_examples=500, deadline=None)
@given(_WORD, _WORD, _WORD)
def test_ssh_words_cannot_be_options(user: str, host: str, rest: str) -> None:
    value = f"ssh://{user}@{host}{rest}"
    try:
        h = parse_host(value, platform="linux")
    except HostError:
        return
    assert h.kind == "ssh"
    assert not h.user.startswith("-")
    assert not h.hostname.startswith("-")
    assert h.hostname != ""
    assert h.socket == "" or h.socket.startswith("/")
    assert _SAFE_SOCKET.match(h.socket)
    args = dial_stdio_args(h)
    dash = args.index("--")
    assert dash > 0
    assert not args[dash + 1].startswith("-")
    # The normal form reads back to the same host.
    assert parse_host(format_host(h), platform="linux") == h


@settings(max_examples=300, deadline=None)
@given(st.text(max_size=40))
def test_any_text_gives_a_host_or_a_host_error(value: str) -> None:
    for platform in ("linux", "win32"):
        with contextlib.suppress(HostError):
            parse_host(value, platform=platform)


def test_is_remote_host() -> None:
    assert is_remote_host("ssh://server")
    assert is_remote_host(" tcp://server:1 ")
    assert not is_remote_host("unix:///run/x.sock")
    assert not is_remote_host("")
    assert not is_remote_host("npipe:////./pipe/x")


def test_ssh_args() -> None:
    h = parse_host("ssh://me@server:2222", platform="linux")
    assert ssh_args(h, "sandpit", "version") == [
        "-o",
        "BatchMode=yes",
        "-p",
        "2222",
        "--",
        "me@server",
        "sandpit",
        "version",
    ]
    with pytest.raises(HostError, match="not an ssh"):
        ssh_args(parse_host("tcp://server:1", platform="linux"))


def test_ssh_command_args() -> None:
    assert ssh_command_args("ssh://server", "sandpit", "ls", "--format=json") == [
        "-o",
        "BatchMode=yes",
        "--",
        "server",
        "sandpit",
        "ls",
        "--format=json",
    ]
    with pytest.raises(HostError, match="program name"):
        ssh_command_args("ssh://server")
    with pytest.raises(HostError, match="program name"):
        ssh_command_args("ssh://server", "-oProxyCommand=x")
    for word in ["a b", "$(id)", ""]:
        with pytest.raises(HostError, match="shell"):
            ssh_command_args("ssh://server", "sandpit", word)
    with pytest.raises(HostError, match="not an ssh"):
        ssh_command_args("tcp://server:1", "sandpit")
