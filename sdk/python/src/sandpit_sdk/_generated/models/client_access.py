from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.client_access_transport import ClientAccessTransport
from ..models.token_scope import TokenScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="ClientAccess")


@_attrs_define
class ClientAccess:
    """How the client of this request is connected, and its scope.

    Attributes:
        transport (ClientAccessTransport): `local`: the local socket. `ssh`: the remote socket. `tls`: the TLS listener.
            `http`: the HTTP listener.
        scope (TokenScope): The scope of a token: `read` < `run` < `admin`. Only `admin` can change policy or secrets.
        token_id (str | Unset):
        token_name (str | Unset):
        certificate_subject (str | Unset): The subject of the client certificate on the TLS listener.
    """

    transport: ClientAccessTransport
    scope: TokenScope
    token_id: str | Unset = UNSET
    token_name: str | Unset = UNSET
    certificate_subject: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        transport = self.transport.value

        scope = self.scope.value

        token_id = self.token_id

        token_name = self.token_name

        certificate_subject = self.certificate_subject

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "transport": transport,
                "scope": scope,
            }
        )
        if token_id is not UNSET:
            field_dict["token_id"] = token_id
        if token_name is not UNSET:
            field_dict["token_name"] = token_name
        if certificate_subject is not UNSET:
            field_dict["certificate_subject"] = certificate_subject

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        transport = ClientAccessTransport(d.pop("transport"))

        scope = TokenScope(d.pop("scope"))

        token_id = d.pop("token_id", UNSET)

        token_name = d.pop("token_name", UNSET)

        certificate_subject = d.pop("certificate_subject", UNSET)

        client_access = cls(
            transport=transport,
            scope=scope,
            token_id=token_id,
            token_name=token_name,
            certificate_subject=certificate_subject,
        )

        client_access.additional_properties = d
        return client_access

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
