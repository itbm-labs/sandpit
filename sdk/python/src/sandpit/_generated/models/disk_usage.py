from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sandbox_usage import SandboxUsage


T = TypeVar("T", bound="DiskUsage")


@_attrs_define
class DiskUsage:
    """
    Attributes:
        templates_bytes (int):
        sandboxes (list[SandboxUsage]):
        total_bytes (int):
        mirror_bytes (int | Unset): The size of the cache of the registry mirror. `total_bytes` includes it.
        build_cache_bytes (int | Unset): The size of the builder sandboxes, which keep the build cache.
            They are not in `sandboxes`. `total_bytes` includes it.
    """

    templates_bytes: int
    sandboxes: list[SandboxUsage]
    total_bytes: int
    mirror_bytes: int | Unset = UNSET
    build_cache_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        templates_bytes = self.templates_bytes

        sandboxes = []
        for sandboxes_item_data in self.sandboxes:
            sandboxes_item = sandboxes_item_data.to_dict()
            sandboxes.append(sandboxes_item)

        total_bytes = self.total_bytes

        mirror_bytes = self.mirror_bytes

        build_cache_bytes = self.build_cache_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "templates_bytes": templates_bytes,
                "sandboxes": sandboxes,
                "total_bytes": total_bytes,
            }
        )
        if mirror_bytes is not UNSET:
            field_dict["mirror_bytes"] = mirror_bytes
        if build_cache_bytes is not UNSET:
            field_dict["build_cache_bytes"] = build_cache_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_usage import SandboxUsage  # noqa: PLC0415

        d = dict(src_dict)
        templates_bytes = d.pop("templates_bytes")

        sandboxes = []
        _sandboxes = d.pop("sandboxes")
        for sandboxes_item_data in _sandboxes:
            sandboxes_item = SandboxUsage.from_dict(sandboxes_item_data)

            sandboxes.append(sandboxes_item)

        total_bytes = d.pop("total_bytes")

        mirror_bytes = d.pop("mirror_bytes", UNSET)

        build_cache_bytes = d.pop("build_cache_bytes", UNSET)

        disk_usage = cls(
            templates_bytes=templates_bytes,
            sandboxes=sandboxes,
            total_bytes=total_bytes,
            mirror_bytes=mirror_bytes,
            build_cache_bytes=build_cache_bytes,
        )

        disk_usage.additional_properties = d
        return disk_usage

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
