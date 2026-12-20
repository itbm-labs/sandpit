from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Resources")


@_attrs_define
class Resources:
    """
    Attributes:
        cpus (int | Unset): Number of CPUs. 0 means the default.
        memory_bytes (int | Unset):
        disk_bytes (int | Unset):
    """

    cpus: int | Unset = UNSET
    memory_bytes: int | Unset = UNSET
    disk_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cpus = self.cpus

        memory_bytes = self.memory_bytes

        disk_bytes = self.disk_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if cpus is not UNSET:
            field_dict["cpus"] = cpus
        if memory_bytes is not UNSET:
            field_dict["memory_bytes"] = memory_bytes
        if disk_bytes is not UNSET:
            field_dict["disk_bytes"] = disk_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        cpus = d.pop("cpus", UNSET)

        memory_bytes = d.pop("memory_bytes", UNSET)

        disk_bytes = d.pop("disk_bytes", UNSET)

        resources = cls(
            cpus=cpus,
            memory_bytes=memory_bytes,
            disk_bytes=disk_bytes,
        )

        resources.additional_properties = d
        return resources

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
