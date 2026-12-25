from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tls_client_bundle_format import TLSClientBundleFormat

if TYPE_CHECKING:
    from ..models.token_created import TokenCreated


T = TypeVar("T", bound="TLSClientBundle")


@_attrs_define
class TLSClientBundle:
    """Everything that a client needs for the TLS listener. It has a
    private key and a token value. Keep it in a file that only you can
    read. The daemon does not keep a copy.

        Attributes:
            format_ (TLSClientBundleFormat):
            name (str):
            host (str): The address to connect to, as `tcp://HOST:PORT`.
            ca_pem (str): The CA certificate of the server certificate.
            cert_pem (str): The client certificate.
            key_pem (str): The private key of the client certificate.
            not_after (datetime.datetime):
            token (TokenCreated):
    """

    format_: TLSClientBundleFormat
    name: str
    host: str
    ca_pem: str
    cert_pem: str
    key_pem: str
    not_after: datetime.datetime
    token: TokenCreated
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def format(self) -> TLSClientBundleFormat:
        """The JSON name of the field format_ (read-only)."""
        return self.format_

    def to_dict(self) -> dict[str, Any]:
        format_ = self.format_.value

        name = self.name

        host = self.host

        ca_pem = self.ca_pem

        cert_pem = self.cert_pem

        key_pem = self.key_pem

        not_after = self.not_after.isoformat()

        token = self.token.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "format": format_,
                "name": name,
                "host": host,
                "ca_pem": ca_pem,
                "cert_pem": cert_pem,
                "key_pem": key_pem,
                "not_after": not_after,
                "token": token,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.token_created import TokenCreated  # noqa: PLC0415

        d = dict(src_dict)
        format_ = TLSClientBundleFormat(d.pop("format"))

        name = d.pop("name")

        host = d.pop("host")

        ca_pem = d.pop("ca_pem")

        cert_pem = d.pop("cert_pem")

        key_pem = d.pop("key_pem")

        not_after = datetime.datetime.fromisoformat(d.pop("not_after"))

        token = TokenCreated.from_dict(d.pop("token"))

        tls_client_bundle = cls(
            format_=format_,
            name=name,
            host=host,
            ca_pem=ca_pem,
            cert_pem=cert_pem,
            key_pem=key_pem,
            not_after=not_after,
            token=token,
        )

        tls_client_bundle.additional_properties = d
        return tls_client_bundle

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
