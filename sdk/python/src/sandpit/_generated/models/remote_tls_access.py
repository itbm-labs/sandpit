from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="RemoteTLSAccess")


@_attrs_define
class RemoteTLSAccess:
    """
    Attributes:
        enabled (bool): True when the TLS listener runs (`remote.tls.listen`).
        custom (bool): True when the settings give your own certificate files. Then the daemon cannot make client
            certificates.
        listen (str | Unset): The address of the listener. With port 0 in the settings, it has the real port.
        names (list[str] | Unset): The DNS names and IP addresses of the server certificate.
        ca_sha256 (str | Unset): The SHA-256 fingerprint of the client CA certificate.
        server_not_after (datetime.datetime | Unset): The time when the server certificate stops.
        server_fingerprint (str | Unset): The SHA-256 fingerprint of the server certificate, in lower-case
            hexadecimal, as `ca_sha256`. Compare it with the certificate
            that the listener shows to a client.
    """

    enabled: bool
    custom: bool
    listen: str | Unset = UNSET
    names: list[str] | Unset = UNSET
    ca_sha256: str | Unset = UNSET
    server_not_after: datetime.datetime | Unset = UNSET
    server_fingerprint: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        custom = self.custom

        listen = self.listen

        names: list[str] | Unset = UNSET
        if not isinstance(self.names, Unset):
            names = self.names

        ca_sha256 = self.ca_sha256

        server_not_after: str | Unset = UNSET
        if not isinstance(self.server_not_after, Unset):
            server_not_after = self.server_not_after.isoformat()

        server_fingerprint = self.server_fingerprint

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "enabled": enabled,
                "custom": custom,
            }
        )
        if listen is not UNSET:
            field_dict["listen"] = listen
        if names is not UNSET:
            field_dict["names"] = names
        if ca_sha256 is not UNSET:
            field_dict["ca_sha256"] = ca_sha256
        if server_not_after is not UNSET:
            field_dict["server_not_after"] = server_not_after
        if server_fingerprint is not UNSET:
            field_dict["server_fingerprint"] = server_fingerprint

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled")

        custom = d.pop("custom")

        listen = d.pop("listen", UNSET)

        names = cast(list[str], d.pop("names", UNSET))

        ca_sha256 = d.pop("ca_sha256", UNSET)

        _server_not_after = d.pop("server_not_after", UNSET)
        server_not_after: datetime.datetime | Unset
        if isinstance(_server_not_after, Unset):
            server_not_after = UNSET
        else:
            server_not_after = datetime.datetime.fromisoformat(_server_not_after)

        server_fingerprint = d.pop("server_fingerprint", UNSET)

        remote_tls_access = cls(
            enabled=enabled,
            custom=custom,
            listen=listen,
            names=names,
            ca_sha256=ca_sha256,
            server_not_after=server_not_after,
            server_fingerprint=server_fingerprint,
        )

        remote_tls_access.additional_properties = d
        return remote_tls_access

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
