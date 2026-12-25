"""The Python examples of README.md run against the fake daemon."""

from __future__ import annotations

import ast
import inspect
import io
import re
import sys
import types
from pathlib import Path
from typing import Any

import pytest

import sandpit_sdk
from conftest import start_fake
from sandpit_sdk import AsyncClient, Client

pytestmark = pytest.mark.anyio

README = Path(__file__).resolve().parents[1] / "README.md"

EXAMPLES = re.findall(r"^```python\n(.*?)^```$", README.read_text(encoding="utf-8"), re.MULTILINE | re.DOTALL)

# The fake daemon has other names and commands than the examples.
NAMES = {
    '"my-box"': '"sdk-claude"',
    '"/home/agent/project/out"': '"/home/sdk/hello.txt"',
    '["bash"]': '["echo", "hi"]',
    '["npm", "test"]': '["echo", "hi"]',
}


class EnoughError(Exception):
    """Stops an example that reads events with no end."""


def test_the_examples_are_there() -> None:
    assert len(EXAMPLES) >= 7
    for name in NAMES:
        assert any(name in example for example in EXAMPLES), f"no example has {name}: remove it from NAMES"


@pytest.mark.parametrize("number", range(len(EXAMPLES)))
async def test_example(number: int, tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    source = EXAMPLES[number].replace("/home/me", str(tmp_path))
    for name, value in NAMES.items():
        source = source.replace(name, value)
    code = compile(source, f"{README.name} example {number + 1}", "exec", flags=ast.PyCF_ALLOW_TOP_LEVEL_AWAIT)
    is_async = bool(code.co_flags & inspect.CO_COROUTINE)
    (tmp_path / "results").mkdir()
    printed: list[Any] = []

    def show(*args: Any) -> None:
        printed.append(args)
        if "events(" in source and len(printed) == 3:
            raise EnoughError

    fake = start_fake("--events", "20ms", "--agent-states")
    try:
        monkeypatch.setenv("SANDPIT_HOST", fake.host)
        monkeypatch.setattr(sys, "stdin", io.TextIOWrapper(io.BytesIO(b"hello\n")))
        monkeypatch.setattr(sys, "stdout", io.TextIOWrapper(io.BytesIO()))
        names = {"print": show, "sandpit_sdk": sandpit_sdk}
        try:
            if is_async:
                async with AsyncClient(fake.host) as client:
                    await types.FunctionType(code, names | {"sp": client})()
            else:
                with Client(fake.host) as client:
                    exec(code, names | {"sp": client})
        except EnoughError:
            assert all(args[0] == "network.decision" for args in printed)
    finally:
        fake.stop()
