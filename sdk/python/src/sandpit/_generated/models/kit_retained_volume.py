from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="KitRetainedVolume")


@_attrs_define
class KitRetainedVolume:
    """A kept block volume that a kit sandbox gets again, with its data.
    The path can come partly from the kits, so show it only as escaped
    text.

        Attributes:
            name (str): The volume name.
            path (str): The guest path of the volume.
            used_bytes (int | Unset): The disk space that the data uses on the host. It is absent when it is not known.
    """

    name: str
    path: str
    used_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        path = self.path

        used_bytes = self.used_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "path": path,
            }
        )
        if used_bytes is not UNSET:
            field_dict["used_bytes"] = used_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        path = d.pop("path")

        used_bytes = d.pop("used_bytes", UNSET)

        kit_retained_volume = cls(
            name=name,
            path=path,
            used_bytes=used_bytes,
        )

        kit_retained_volume.additional_properties = d
        return kit_retained_volume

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
