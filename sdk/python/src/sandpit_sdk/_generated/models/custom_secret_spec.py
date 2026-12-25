from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_place import SecretPlace
from ..types import UNSET, Unset

T = TypeVar("T", bound="CustomSecretSpec")


@_attrs_define
class CustomSecretSpec:
    """The definition of a custom secret. The daemon replaces the placeholder
    with the value only in requests to `hosts`, and only in `places`. The
    placeholder in a request to another host is a credential misuse, and
    the daemon blocks the request. It also blocks a request to a host of
    the secret with the placeholder in another place.

    Give `hosts`, or `host` for one host.

        Attributes:
            host (str | Unset): One host that gets the value, as an item of `hosts`.
            hosts (list[str] | Unset): The hosts that get the value, for example `api.stripe.com`. Use a
                host name or an IP address, with an optional `:port`.
                `*.example.com` is for the names with one more label, for
                example `api.example.com`. `**.example.com` is for all names
                below `example.com`. A wildcard is not for `example.com` itself:
                add that host too. The wildcard is the first label only, and the
                domain after it must belong to one owner: `*.com` and
                `*.github.io` are not valid.
            places (list[SecretPlace] | Unset): The places of a request where the daemon replaces the placeholder.
                The default for a new definition is `header` only. A server can
                show the query and the body to other people, for example in a log
                or in a web page, so add them only when the service needs them.
            env (list[str] | Unset): The guest variables that get the placeholder, for example `STRIPE_API_KEY`.
            prefix (str | Unset): The start of the placeholder, for tools that check the format of a key. The default is
                `sandpit-cs-`.
    """

    host: str | Unset = UNSET
    hosts: list[str] | Unset = UNSET
    places: list[SecretPlace] | Unset = UNSET
    env: list[str] | Unset = UNSET
    prefix: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        host = self.host

        hosts: list[str] | Unset = UNSET
        if not isinstance(self.hosts, Unset):
            hosts = self.hosts

        places: list[str] | Unset = UNSET
        if not isinstance(self.places, Unset):
            places = []
            for places_item_data in self.places:
                places_item = places_item_data.value
                places.append(places_item)

        env: list[str] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env

        prefix = self.prefix

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if host is not UNSET:
            field_dict["host"] = host
        if hosts is not UNSET:
            field_dict["hosts"] = hosts
        if places is not UNSET:
            field_dict["places"] = places
        if env is not UNSET:
            field_dict["env"] = env
        if prefix is not UNSET:
            field_dict["prefix"] = prefix

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        host = d.pop("host", UNSET)

        hosts = cast(list[str], d.pop("hosts", UNSET))

        _places = d.pop("places", UNSET)
        places: list[SecretPlace] | Unset = UNSET
        if _places is not UNSET:
            places = []
            for places_item_data in _places:
                places_item = SecretPlace(places_item_data)

                places.append(places_item)

        env = cast(list[str], d.pop("env", UNSET))

        prefix = d.pop("prefix", UNSET)

        custom_secret_spec = cls(
            host=host,
            hosts=hosts,
            places=places,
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
