"""Tests of the names in pyproject.toml."""

from __future__ import annotations

import keyword
import tomllib
from pathlib import Path

import attrs
import pytest

import sandpit_sdk
from sandpit_sdk import models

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


def test_json_names() -> None:
    """The models give the JSON name of a field such as type_, read-only
    (scripts/json_names.py). A keyword of Python cannot be such a name."""
    event = models.Event.from_dict({"seq": 1, "time": "2026-01-02T03:04:05Z", "type": "sandbox.state", "data": {}})
    assert event.type == event.type_ == "sandbox.state"
    assert event.to_dict()["type"] == "sandbox.state"
    with pytest.raises(AttributeError):
        event.type = "x"  # type: ignore[misc]
    missing = [
        f"{name}.{field.name}"
        for name, model in vars(models).items()
        if attrs.has(model)
        for field in attrs.fields(model)
        if field.name.endswith("_") and not isinstance(getattr(model, field.name[:-1], None), property)
    ]
    assert [m for m in missing if not keyword.iskeyword(m.rpartition(".")[2][:-1])] == []
    assert missing == ["CheckpointDiff.from_"]
