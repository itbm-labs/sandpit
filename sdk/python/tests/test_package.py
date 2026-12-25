"""Tests of the names in pyproject.toml."""

from __future__ import annotations

import tomllib
from pathlib import Path

import sandpit_sdk

PROJECT = Path(__file__).resolve().parent.parent


def test_the_package_has_its_own_import_name() -> None:
    """The name sandpit on PyPI is another project, and it has the import
    name sandpit and the command sandpit. The two packages must install next
    to each other, so the SDK writes only the folder sandpit_sdk and has no
    command."""
    data = tomllib.loads((PROJECT / "pyproject.toml").read_text(encoding="utf-8"))
    assert data["project"]["name"] == "sandpit-sdk"
    assert data["tool"]["hatch"]["build"]["targets"]["wheel"]["packages"] == ["src/sandpit_sdk"]
    assert "scripts" not in data["project"] and "gui-scripts" not in data["project"]
    assert sandpit_sdk.__name__ == "sandpit_sdk"
    names = {p.name for p in (PROJECT / "src").iterdir() if any(p.glob("*.py"))}
    assert names == {"sandpit_sdk"}
