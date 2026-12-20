from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CustomSecretSpec")


@_attrs_define
class CustomSecretSpec:
    """The definition of a custom secret. The daemon replaces the placeholder
    with the value only in requests to `host`, in headers, in the query
    and in the body. The placeholder in a request to another host is a
    credential misuse, and the daemon blocks the request.

        Attributes:
            host (str): The one host that gets the value, for example `api.stripe.com`.
                Use a host name or an IP address, with an optional `:port`. Do
                not use `*` or `**`.
            env (list[str] | Unset): The guest variables that get the placeholder, for example `STRIPE_API_KEY`.
            prefix (str | Unset): The start of the placeholder, for tools that check the format of a key. The default is
                `sandpit-cs-`.
    """

    host: str
    env: list[str] | Unset = UNSET
    prefix: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        host = self.host

        env: list[str] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env

        prefix = self.prefix

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "host": host,
            }
        )
        if env is not UNSET:
            field_dict["env"] = env
        if prefix is not UNSET:
            field_dict["prefix"] = prefix

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        host = d.pop("host")

        env = cast(list[str], d.pop("env", UNSET))

        prefix = d.pop("prefix", UNSET)

        custom_secret_spec = cls(
            host=host,
            env=env,
            prefix=prefix,
        )

        custom_secret_spec.additional_properties = d
        return custom_secret_spec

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
