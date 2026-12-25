from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BundleAccessExtension")


@_attrs_define
class BundleAccessExtension:
    """Set for a sandbox that was created with `credentials: false` or
    `mcp: false`. The new sandbox gets the same values. A daemon that does
    not know this extension refuses the import.

        Attributes:
            no_credentials (bool | Unset):  Default: False.
            no_mcp (bool | Unset):  Default: False.
    """

    no_credentials: bool | Unset = False
    no_mcp: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        no_credentials = self.no_credentials

        no_mcp = self.no_mcp

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if no_credentials is not UNSET:
            field_dict["no_credentials"] = no_credentials
        if no_mcp is not UNSET:
            field_dict["no_mcp"] = no_mcp

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        no_credentials = d.pop("no_credentials", UNSET)

        no_mcp = d.pop("no_mcp", UNSET)

        bundle_access_extension = cls(
            no_credentials=no_credentials,
            no_mcp=no_mcp,
        )

        bundle_access_extension.additional_properties = d
        return bundle_access_extension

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
