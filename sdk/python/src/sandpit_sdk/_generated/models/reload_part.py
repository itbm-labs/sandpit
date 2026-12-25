from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ReloadPart")


@_attrs_define
class ReloadPart:
    """The result of one part of a reload.

    Attributes:
        name (str): The part: `settings`, `policy`, `org_policy`, `event_sinks` or `mcp`. A later version can add parts.
        ok (bool):
        error (str | Unset): Why the reload of the part failed. The old state of the part stays.
        detail (str | Unset): The new state of the part, for example the number of rules.
    """

    name: str
    ok: bool
    error: str | Unset = UNSET
    detail: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        ok = self.ok

        error = self.error

        detail = self.detail

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "ok": ok,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if detail is not UNSET:
            field_dict["detail"] = detail

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        ok = d.pop("ok")

        error = d.pop("error", UNSET)

        detail = d.pop("detail", UNSET)

        reload_part = cls(
            name=name,
            ok=ok,
            error=error,
            detail=detail,
        )

        reload_part.additional_properties = d
        return reload_part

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
