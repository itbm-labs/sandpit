from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_ref_args import KitRefArgs


T = TypeVar("T", bound="BundleKitExtension")


@_attrs_define
class BundleKitExtension:
    """The kits of a sandbox in a move bundle. The target daemon needs a grant for them.

    Attributes:
        refs (list[KitRefArgs]):
        lock (str): The lock of the kit composition, as JSON text.
        surface_sha256 (str | Unset): The SHA-256 of the permission surface.
    """

    refs: list[KitRefArgs]
    lock: str
    surface_sha256: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        refs = []
        for refs_item_data in self.refs:
            refs_item = refs_item_data.to_dict()
            refs.append(refs_item)

        lock = self.lock

        surface_sha256 = self.surface_sha256

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "refs": refs,
                "lock": lock,
            }
        )
        if surface_sha256 is not UNSET:
            field_dict["surface_sha256"] = surface_sha256

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415

        d = dict(src_dict)
        refs = []
        _refs = d.pop("refs")
        for refs_item_data in _refs:
            refs_item = KitRefArgs.from_dict(refs_item_data)

            refs.append(refs_item)

        lock = d.pop("lock")

        surface_sha256 = d.pop("surface_sha256", UNSET)

        bundle_kit_extension = cls(
            refs=refs,
            lock=lock,
            surface_sha256=surface_sha256,
        )

        bundle_kit_extension.additional_properties = d
        return bundle_kit_extension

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
