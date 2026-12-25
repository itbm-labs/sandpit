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
        value (str): The value. It must not be empty, except with `dry_run` or `keep_value`.
        keep_value (bool | Unset): Change the definition of a custom secret and keep its value. Send
            `custom` and an empty `value`. Each field that `custom` does not
            have keeps its value too. When `custom` has a new host, the host
            gets the value that the secret has.
        custom (CustomSecretSpec | Unset): The definition of a custom secret. The daemon replaces the placeholder
            with the value only in requests to `hosts`, and only in `places`. The
            placeholder in a request to another host is a credential misuse, and
            the daemon blocks the request. It also blocks a request to a host of
            the secret with the placeholder in another place.

            Give `hosts`, or `host` for one host.
    """

    value: str
    keep_value: bool | Unset = UNSET
    custom: CustomSecretSpec | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        value = self.value

        keep_value = self.keep_value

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
        if keep_value is not UNSET:
            field_dict["keep_value"] = keep_value
        if custom is not UNSET:
            field_dict["custom"] = custom

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_secret_spec import CustomSecretSpec  # noqa: PLC0415

        d = dict(src_dict)
        value = d.pop("value")

        keep_value = d.pop("keep_value", UNSET)

        _custom = d.pop("custom", UNSET)
        custom: CustomSecretSpec | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = CustomSecretSpec.from_dict(_custom)

        secret_value = cls(
            value=value,
            keep_value=keep_value,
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
