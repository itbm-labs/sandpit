from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretHelperRef")


@_attrs_define
class SecretHelperRef:
    """
    Attributes:
        helper (str): The name of the credential helper: the program `sandpit-credential-<helper>`, for example `vault`.
        key (str): The key of the value in the helper.
        cache_seconds (int | Unset): How long the daemon keeps the value in memory. 0 means the setting
            `credential_helpers.cache_ttl`.
    """

    helper: str
    key: str
    cache_seconds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        helper = self.helper

        key = self.key

        cache_seconds = self.cache_seconds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "helper": helper,
                "key": key,
            }
        )
        if cache_seconds is not UNSET:
            field_dict["cache_seconds"] = cache_seconds

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        helper = d.pop("helper")

        key = d.pop("key")

        cache_seconds = d.pop("cache_seconds", UNSET)

        secret_helper_ref = cls(
            helper=helper,
            key=key,
            cache_seconds=cache_seconds,
        )

        secret_helper_ref.additional_properties = d
        return secret_helper_ref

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
