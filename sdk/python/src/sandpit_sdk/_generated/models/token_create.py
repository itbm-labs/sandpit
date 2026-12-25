from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.token_scope import TokenScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="TokenCreate")


@_attrs_define
class TokenCreate:
    """
    Attributes:
        name (str): 1 to 64 characters: lower-case letters, digits, `.`, `_` and `-`.
        scope (TokenScope): The scope of a token: `read` < `run` < `admin`. Only `admin` can change policy or secrets.
        description (str | Unset):
        expires_in (int | Unset): Seconds until the token stops. 0 means that it never stops. The default is 90 days.
            Default: 7776000.
        roots (list[str] | Unset): Absolute host folders that a `run` token can use. Only for the scope `run`.
        ephemeral (bool | Unset): Keep the token in memory only. It stops when the daemon stops. Default: False.
    """

    name: str
    scope: TokenScope
    description: str | Unset = UNSET
    expires_in: int | Unset = 7776000
    roots: list[str] | Unset = UNSET
    ephemeral: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        scope = self.scope.value

        description = self.description

        expires_in = self.expires_in

        roots: list[str] | Unset = UNSET
        if not isinstance(self.roots, Unset):
            roots = self.roots

        ephemeral = self.ephemeral

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "scope": scope,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if expires_in is not UNSET:
            field_dict["expires_in"] = expires_in
        if roots is not UNSET:
            field_dict["roots"] = roots
        if ephemeral is not UNSET:
            field_dict["ephemeral"] = ephemeral

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        scope = TokenScope(d.pop("scope"))

        description = d.pop("description", UNSET)

        expires_in = d.pop("expires_in", UNSET)

        roots = cast(list[str], d.pop("roots", UNSET))

        ephemeral = d.pop("ephemeral", UNSET)

        token_create = cls(
            name=name,
            scope=scope,
            description=description,
            expires_in=expires_in,
            roots=roots,
            ephemeral=ephemeral,
        )

        token_create.additional_properties = d
        return token_create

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
