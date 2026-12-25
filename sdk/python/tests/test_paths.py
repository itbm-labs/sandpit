"""Tests of the runtime folder, the socket and the named pipe of the local daemon."""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path

import pytest
from hypothesis import given
from hypothesis import strategies as st

from conftest import TS_TESTDATA
from sandpit_sdk import (
    PIPE_PREFIX,
    DaemonHost,
    PathEnv,
    SDKError,
    UnsafeDirError,
    check_runtime_dir,
    default_socket,
    go_to_lower,
    pipe_name,
    resolve_host,
    runtime_dir,
    windows_clean,
    windows_runtime_dir,
)
from sandpit_sdk.paths import mac_runtime_dir

# The SID and the names come from TestPipeName of the Go package
# internal/paths. The name must not change between versions: the CLI of one
# version finds the daemon of another version by it.
TEST_SID = "S-1-5-21-1004336348-1177238915-682003330-1001"


def test_pipe_name_of_go() -> None:
    want = {
        "C:\\Users\\me\\AppData\\Local\\sandpit\\run": f"\\\\.\\pipe\\sandpitd-{TEST_SID}-33262805",
        "c:\\users\\ME\\appdata\\local\\SANDPIT\\run": f"\\\\.\\pipe\\sandpitd-{TEST_SID}-33262805",
        "D:\\sandpit-run": f"\\\\.\\pipe\\sandpitd-{TEST_SID}-70b9d727",
    }
    for d, name in want.items():
        assert pipe_name(TEST_SID, d) == name, d


def test_pipe_name_for_each_folder_and_user() -> None:
    a = pipe_name(TEST_SID, "C:\\a\\run")
    b = pipe_name(TEST_SID, "C:\\b\\run")
    assert a != b
    assert pipe_name("S-1-5-21-1-2-3-1002", "C:\\a\\run") != a
    assert a.startswith(PIPE_PREFIX)
    # Windows allows 256 characters in a pipe name.
    long = pipe_name("S-1-5-21-4294967295-4294967295-4294967295-4294967295", "C:\\a\\run")
    assert len(long.encode()) <= 256


def test_pipe_name_cleans_the_folder() -> None:
    want = pipe_name(TEST_SID, "C:\\Users\\me\\AppData\\Local\\sandpit\\run")
    assert pipe_name(TEST_SID, "C:/Users/me/AppData/Local/sandpit/run/") == want
    assert pipe_name(TEST_SID, "C:\\Users\\me\\AppData\\Local\\.\\x\\..\\sandpit\\run") == want


def test_go_to_lower() -> None:
    assert go_to_lower("ABC\\Ä") == "abc\\ä"
    assert go_to_lower("\u0130") == "i"
    assert go_to_lower("ΣΑΣ") == "σασ"


CLEAN = json.loads((TS_TESTDATA / "windows-clean.json").read_text())


def test_windows_clean_of_go() -> None:
    assert len(CLEAN["tests"]) > 50
    bad = []
    for given_path, want in CLEAN["tests"]:
        got = windows_clean(given_path)
        if got != want:
            bad.append(f"Clean({given_path!r}) = {got!r}, want {want!r}")
        again = windows_clean(want)
        if again != want:
            bad.append(f"Clean({want!r}) = {again!r}, want {want!r}")
    assert bad == []


def test_windows_clean_of_random_paths() -> None:
    # Go's Clean on Windows does not always give a clean result: for
    # example, Clean(`\:`) is `\:.`. So the test compares with Go, and does
    # not clean twice.
    assert len(CLEAN["random"]) > 1000
    bad = [
        f"Clean({p!r}) = {windows_clean(p)!r}, want {want!r}" for p, want in CLEAN["random"] if windows_clean(p) != want
    ]
    assert bad == []


@given(st.lists(st.sampled_from(["a", ".", "..", "\\", "/", ":", "C:", "?", "UNC", "\\\\"]), max_size=12))
def test_windows_clean_never_empty(parts: list[str]) -> None:
    assert windows_clean("".join(parts)) != ""


# The limits of the Go package: an AF_UNIX socket path has at most 107
# bytes, and a sandbox socket needs 41 bytes after the folder.
MAX_SOCKET_PATH = 107
ROOM = len("\\sb\\") + 12 + 1 + 24


def test_windows_runtime_dir() -> None:
    short = "C:\\Users\\me\\AppData\\Local"
    assert windows_runtime_dir(short) == f"{short}\\sandpit\\run"
    assert windows_runtime_dir(f"{short}\\") == f"{short}\\sandpit\\run"
    assert windows_runtime_dir(f"{short}/") == f"{short}\\sandpit\\run"
    limit = MAX_SOCKET_PATH - ROOM - len("\\sandpit\\run")
    edge = "C:\\Users\\" + "u" * (limit - len("C:\\Users\\"))
    assert len(edge) == limit
    assert windows_runtime_dir(edge) == f"{edge}\\sandpit\\run"
    assert windows_runtime_dir(f"{edge}u") == f"{edge}u\\sp"
    sock = windows_runtime_dir(edge) + "\\sb\\0123456789ab\\" + "s" * 24
    assert len(sock) <= MAX_SOCKET_PATH


def test_runtime_dir_rules() -> None:
    env = {"SANDPIT_RUNTIME_DIR": "/srv/sp", "XDG_RUNTIME_DIR": "/run/user/7"}
    assert runtime_dir(PathEnv(platform="linux", env=env)) == "/srv/sp"
    assert runtime_dir(PathEnv(platform="win32", env={"SANDPIT_RUNTIME_DIR": "D:\\run"})) == "D:\\run"
    assert (
        runtime_dir(PathEnv(platform="linux", env={"XDG_RUNTIME_DIR": "/run/user/7"}, uid=7)) == "/run/user/7/sandpit"
    )
    # No /run/user/<uid> folder exists for this user ID.
    uid = 4_000_000_001
    assert runtime_dir(PathEnv(platform="linux", env={"TMPDIR": "/var/tmp"}, uid=uid)) == f"/var/tmp/sandpit-{uid}"
    assert runtime_dir(PathEnv(platform="darwin", env={}, uid=uid)) == f"/tmp/sandpit-{uid}"


def test_runtime_dir_on_macos() -> None:
    uid = 4_000_000_001
    env = {"HOME": "/Users/me", "TMPDIR": "/var/tmp"}
    assert runtime_dir(PathEnv(platform="darwin", env=env, uid=uid)) == "/Users/me/.sandpit/run"
    assert runtime_dir(PathEnv(platform="linux", env=env, uid=uid)) == f"/var/tmp/sandpit-{uid}"
    # The longest home folder: the socket paths of a sandbox fit in 103 bytes.
    longest = "/Users/" + "a" * 42
    assert mac_runtime_dir(longest) == longest + "/.sandpit/run"
    assert mac_runtime_dir(longest + "a") == ""
    env["HOME"] = longest + "a"
    assert runtime_dir(PathEnv(platform="darwin", env=env, uid=uid)) == f"/var/tmp/sandpit-{uid}"


def test_runtime_dir_on_windows() -> None:
    env = {"LOCALAPPDATA": "C:\\Users\\me\\AppData\\Local"}
    assert runtime_dir(PathEnv(platform="win32", env=env)) == "C:\\Users\\me\\AppData\\Local\\sandpit\\run"
    with pytest.raises(SDKError, match="LOCALAPPDATA"):
        runtime_dir(PathEnv(platform="win32", env={}))
    with pytest.raises(SDKError, match="SANDPIT_RUNTIME_DIR"):
        runtime_dir(PathEnv(platform="win32", env={"LOCALAPPDATA": "relative"}))


def test_default_socket() -> None:
    assert default_socket(PathEnv(platform="linux", env={"SANDPIT_RUNTIME_DIR": "/srv/sp"})) == "/srv/sp/sandpitd.sock"
    env = {"LOCALAPPDATA": "C:\\Users\\me\\AppData\\Local"}
    assert default_socket(PathEnv(platform="win32", env=env, sid=TEST_SID)) == (
        f"\\\\.\\pipe\\sandpitd-{TEST_SID}-33262805"
    )


def test_resolve_host_on_windows_gives_the_pipe(tmp_path: Path) -> None:
    env = {"SANDPIT_RUNTIME_DIR": str(tmp_path / "missing")}
    h = resolve_host("", PathEnv(platform="win32", env=env, sid=TEST_SID))
    assert h.kind == "local"
    assert h.socket.startswith(f"{PIPE_PREFIX}sandpitd-{TEST_SID}-")


unix_only = pytest.mark.skipif(sys.platform == "win32", reason="the modes and the owners of Unix")


def _dir(root: Path, name: str, mode: int = 0o700) -> str:
    d = root / name
    d.mkdir()
    d.chmod(mode)
    return str(d)


@unix_only
def test_check_runtime_dir_accepts_private_and_missing(tmp_path: Path) -> None:
    check_runtime_dir(_dir(tmp_path, "good"))
    check_runtime_dir(_dir(tmp_path, "group-read", 0o750))
    check_runtime_dir(str(tmp_path / "missing"))


@unix_only
def test_check_runtime_dir_refuses_open_folder(tmp_path: Path) -> None:
    d = _dir(tmp_path, "open", 0o777)
    with pytest.raises(UnsafeDirError) as info:
        check_runtime_dir(d)
    assert info.value.why == "can be changed by other users (mode 0777)"
    assert "SANDPIT_RUNTIME_DIR" in info.value.hint
    assert str(info.value) == f"runtime folder {d} can be changed by other users (mode 0777)"
    with pytest.raises(UnsafeDirError, match="mode 0770"):
        check_runtime_dir(_dir(tmp_path, "group-write", 0o770))


@unix_only
def test_check_runtime_dir_refuses_link_and_file(tmp_path: Path) -> None:
    target = _dir(tmp_path, "target")
    link = tmp_path / "link"
    link.symlink_to(target)
    with pytest.raises(UnsafeDirError, match="is a symbolic link"):
        check_runtime_dir(str(link))
    f = tmp_path / "file"
    f.write_text("")
    with pytest.raises(UnsafeDirError, match="is not a folder"):
        check_runtime_dir(str(f))


@unix_only
def test_check_runtime_dir_refuses_other_user(tmp_path: Path) -> None:
    d = _dir(tmp_path, "other")
    with pytest.raises(UnsafeDirError, match="belongs to another user"):
        check_runtime_dir(d, PathEnv(uid=os.getuid() + 1))


@pytest.mark.skipif(sys.platform == "win32" or os.getuid() != 0, reason="needs root")
def test_check_runtime_dir_refuses_folder_of_other_user_as_root(tmp_path: Path) -> None:
    d = _dir(tmp_path, "chowned")
    os.chown(d, 12345, 12345)
    with pytest.raises(UnsafeDirError) as info:
        check_runtime_dir(d)
    assert str(info.value) == f"runtime folder {d} belongs to another user (uid 12345)"


@unix_only
def test_resolve_host_checks_the_runtime_folder(tmp_path: Path) -> None:
    good = _dir(tmp_path, "resolve")
    h = resolve_host("", PathEnv(platform="linux", env={"SANDPIT_RUNTIME_DIR": good}))
    assert h == DaemonHost("local", socket=os.path.join(good, "sandpitd.sock"))
    open_dir = _dir(tmp_path, "resolve-open", 0o777)
    with pytest.raises(UnsafeDirError):
        resolve_host(" ", PathEnv(platform="linux", env={"SANDPIT_RUNTIME_DIR": open_dir}))
    # A host value does not use the runtime folder.
    h = resolve_host("unix:///x.sock", PathEnv(platform="linux", env={"SANDPIT_RUNTIME_DIR": open_dir}))
    assert h.socket == "/x.sock"
