from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.token_scope import TokenScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="TLSClientCreate")


@_attrs_define
class TLSClientCreate:
    """
    Attributes:
        name (str): The name of the token and of the certificate.
        scope (TokenScope): The scope of a token: `read` < `run` < `admin`. Only `admin` can change policy or secrets.
        expires_in (int | Unset): Seconds until the token and the certificate stop. The default is 90 days. Default:
            7776000.
        roots (list[str] | Unset):
    """

    name: str
    scope: TokenScope
    expires_in: int | Unset = 7776000
    roots: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        scope = self.scope.value

        expires_in = self.expires_in

        roots: list[str] | Unset = UNSET
        if not isinstance(self.roots, Unset):
            roots = self.roots

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "scope": scope,
            }
        )
        if expires_in is not UNSET:
            field_dict["expires_in"] = expires_in
        if roots is not UNSET:
            field_dict["roots"] = roots

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        scope = TokenScope(d.pop("scope"))

        expires_in = d.pop("expires_in", UNSET)

        roots = cast(list[str], d.pop("roots", UNSET))

        tls_client_create = cls(
            name=name,
            scope=scope,
            expires_in=expires_in,
            roots=roots,
        )

        tls_client_create.additional_properties = d
        return tls_client_create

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
