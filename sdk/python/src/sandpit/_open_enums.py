"""Accept the enum values that this version of the SDK does not know.

A newer daemon can add a value to an enum of the API, for example a new
state of a sandbox. The generated models refuse a value that is not in the
API contract of this SDK, so one new value would make a whole answer
fail. The Go SDK and the TypeScript SDK keep such a value as a string.

open_enums gives each generated enum a _missing_ method. A string that is
not a member becomes a new member with that value and the name UNKNOWN.
The new member is equal to its string, as the other members are. A value
that is not a string still gives a ValueError.
"""

from __future__ import annotations

import enum
from typing import Any

from ._generated import models

UNKNOWN_NAME = "UNKNOWN"
"""The name of a member that the SDK made for an unknown value."""


def _missing(cls: Any, value: object) -> Any:
    if not isinstance(value, str):
        return None
    member = str.__new__(cls, value)
    member._name_ = UNKNOWN_NAME
    member._value_ = value
    return member


def open_enums() -> None:
    """Give each enum of the generated models the _missing_ method of this module."""
    for value in vars(models).values():
        if (
            isinstance(value, type)
            and issubclass(value, enum.Enum)
            and issubclass(value, str)
            and value.__module__.startswith(models.__name__)
        ):
            value._missing_ = classmethod(_missing)  # type: ignore[assignment]


def is_known(member: enum.Enum) -> bool:
    """Tell if member is a value of the API contract of this SDK, not a value that the SDK made."""
    return member._value_ in type(member)._value2member_map_
