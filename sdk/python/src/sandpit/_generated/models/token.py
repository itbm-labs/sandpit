from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.token_scope import TokenScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="Token")


@_attrs_define
class Token:
    """An API token. No field has the token value.

    Attributes:
        id (str):
        name (str):
        scope (TokenScope): The scope of a token: `read` < `run` < `admin`. Only `admin` can change policy or secrets.
        created_at (datetime.datetime):
        description (str | Unset):
        roots (list[str] | Unset): The host folders that a `run` token can use as a workspace or a mount. A `run` token
            with no roots makes only sandboxes with no workspace.
        ephemeral (bool | Unset): True for a token that the daemon keeps in memory only. It stops when the daemon stops.
        expires_at (datetime.datetime | Unset):
        last_used_at (datetime.datetime | Unset): The time of the last use, rounded down to the start of the minute.
    """

    id: str
    name: str
    scope: TokenScope
    created_at: datetime.datetime
    description: str | Unset = UNSET
    roots: list[str] | Unset = UNSET
    ephemeral: bool | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    last_used_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        scope = self.scope.value

        created_at = self.created_at.isoformat()

        description = self.description

        roots: list[str] | Unset = UNSET
        if not isinstance(self.roots, Unset):
            roots = self.roots

        ephemeral = self.ephemeral

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        last_used_at: str | Unset = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "scope": scope,
                "created_at": created_at,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if roots is not UNSET:
            field_dict["roots"] = roots
        if ephemeral is not UNSET:
            field_dict["ephemeral"] = ephemeral
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        scope = TokenScope(d.pop("scope"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        description = d.pop("description", UNSET)

        roots = cast(list[str], d.pop("roots", UNSET))

        ephemeral = d.pop("ephemeral", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: datetime.datetime | Unset
        if isinstance(_last_used_at, Unset):
            last_used_at = UNSET
        else:
            last_used_at = datetime.datetime.fromisoformat(_last_used_at)

        token = cls(
            id=id,
            name=name,
            scope=scope,
            created_at=created_at,
            description=description,
            roots=roots,
            ephemeral=ephemeral,
            expires_at=expires_at,
            last_used_at=last_used_at,
        )

        token.additional_properties = d
        return token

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
