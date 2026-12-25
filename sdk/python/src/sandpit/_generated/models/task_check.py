from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="TaskCheck")


@_attrs_define
class TaskCheck:
    """
    Attributes:
        passed (bool): True for the exit code 0.
        duration_ms (int):
        exit_code (int | Unset): Not set when the command did not end.
        error (str | Unset):
    """

    passed: bool
    duration_ms: int
    exit_code: int | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        passed = self.passed

        duration_ms = self.duration_ms

        exit_code = self.exit_code

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "passed": passed,
                "duration_ms": duration_ms,
            }
        )
        if exit_code is not UNSET:
            field_dict["exit_code"] = exit_code
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        passed = d.pop("passed")

        duration_ms = d.pop("duration_ms")

        exit_code = d.pop("exit_code", UNSET)

        error = d.pop("error", UNSET)

        task_check = cls(
            passed=passed,
            duration_ms=duration_ms,
            exit_code=exit_code,
            error=error,
        )

        task_check.additional_properties = d
        return task_check

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
