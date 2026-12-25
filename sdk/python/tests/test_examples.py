"""The tests of examples/python-sdk/run_in_sandbox.py with the fake daemon."""

from __future__ import annotations

import importlib.util
import io
from pathlib import Path
from types import ModuleType

import pytest

from conftest import ROOT, Fake

EXAMPLE = ROOT / "examples" / "python-sdk" / "run_in_sandbox.py"


@pytest.fixture(scope="module")
def example() -> ModuleType:
    spec = importlib.util.spec_from_file_location("run_in_sandbox", EXAMPLE)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def run(example: ModuleType, fake: Fake, folder: Path, *command: str) -> tuple[int, str]:
    out = io.StringIO()
    with example.Client(fake.host) as client:
        code = example.run(client, folder, list(command), out, "alpine:3.22")
        names = [sandbox.name for sandbox in client.list_sandboxes()]
    assert not [name for name in names if name.startswith("try-")], "the example leaves its sandbox"
    return code, out.getvalue()


def test_run(example: ModuleType, fake: Fake, tmp_path: Path) -> None:
    code, out = run(example, fake, tmp_path, "echo", "hello\x1b[31m")
    assert code == 0
    assert out.startswith("hello?[31m\nExit code 0, ")


def test_exit_code(example: ModuleType, fake: Fake, tmp_path: Path) -> None:
    code, out = run(example, fake, tmp_path, "exit", "3")
    assert code == 3
    assert "Exit code 3" in out


def test_main(
    example: ModuleType,
    fake: Fake,
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    monkeypatch.setenv("SANDPIT_HOST", fake.host)
    assert example.main([str(tmp_path), "echo", "hello"]) == 0
    assert "hello" in capsys.readouterr().out
    monkeypatch.setenv("SANDPIT_HOST", f"unix://{tmp_path}/none.sock")
    assert example.main([str(tmp_path), "echo", "hello"]) == 125
    assert capsys.readouterr().err.startswith("error: ")


@pytest.mark.parametrize("args", [[], ["."], ["no-such-folder", "true"]])
def test_usage(example: ModuleType, args: list[str]) -> None:
    with pytest.raises(SystemExit) as stop:
        example.main(args)
    assert stop.value.code == 2


def test_clean_writer(example: ModuleType) -> None:
    out = io.StringIO()
    writer = example.CleanWriter(out)
    # A character in two parts, control characters and a bidi control.
    for part in (b"caf\xc3", b"\xa9\t1\r\n", b"\x07\xe2\x80\xae\xff"):
        assert writer.write(part) == len(part)
    assert out.getvalue() == "café\t1?\n??\ufffd"
