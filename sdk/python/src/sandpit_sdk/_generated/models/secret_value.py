from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.custom_secret_spec import CustomSecretSpec


T = TypeVar("T", bound="SecretValue")


@_attrs_define
class SecretValue:
    """
    Attributes:
        value (str):
        custom (CustomSecretSpec | Unset): The definition of a custom secret. The daemon replaces the placeholder
            with the value only in requests to `host`, in headers, in the query
            and in the body. The placeholder in a request to another host is a
            credential misuse, and the daemon blocks the request.
    """

    value: str
    custom: CustomSecretSpec | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        value = self.value

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "value": value,
            }
        )
        if custom is not UNSET:
            field_dict["custom"] = custom

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_secret_spec import CustomSecretSpec  # noqa: PLC0415

        d = dict(src_dict)
        value = d.pop("value")

        _custom = d.pop("custom", UNSET)
        custom: CustomSecretSpec | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = CustomSecretSpec.from_dict(_custom)

        secret_value = cls(
            value=value,
            custom=custom,
        )

        secret_value.additional_properties = d
        return secret_value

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
