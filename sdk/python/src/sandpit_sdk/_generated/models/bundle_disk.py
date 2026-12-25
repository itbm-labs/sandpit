from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BundleDisk")


@_attrs_define
class BundleDisk:
    """
    Attributes:
        formats (list[str]): The disk forms in the bundle: `rootfs-layer` or `disk-image`.
        layer_bytes (int):
        image_bytes (int | Unset):
    """

    formats: list[str]
    layer_bytes: int
    image_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        formats = self.formats

        layer_bytes = self.layer_bytes

        image_bytes = self.image_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "formats": formats,
                "layer_bytes": layer_bytes,
            }
        )
        if image_bytes is not UNSET:
            field_dict["image_bytes"] = image_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        formats = cast(list[str], d.pop("formats"))

        layer_bytes = d.pop("layer_bytes")

        image_bytes = d.pop("image_bytes", UNSET)

        bundle_disk = cls(
            formats=formats,
            layer_bytes=layer_bytes,
            image_bytes=image_bytes,
        )

        bundle_disk.additional_properties = d
        return bundle_disk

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
