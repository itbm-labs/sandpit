from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="BuildCacheClear")


@_attrs_define
class BuildCacheClear:
    """
    Attributes:
        removed (int): The number of builder sandboxes that the daemon removed.
        freed_bytes (int): The bytes that the daemon removed.
        in_use (int): The number of builder sandboxes that a build uses. They stay.
    """

    removed: int
    freed_bytes: int
    in_use: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        removed = self.removed

        freed_bytes = self.freed_bytes

        in_use = self.in_use

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "removed": removed,
                "freed_bytes": freed_bytes,
                "in_use": in_use,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        removed = d.pop("removed")

        freed_bytes = d.pop("freed_bytes")

        in_use = d.pop("in_use")

        build_cache_clear = cls(
            removed=removed,
            freed_bytes=freed_bytes,
            in_use=in_use,
        )

        build_cache_clear.additional_properties = d
        return build_cache_clear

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
