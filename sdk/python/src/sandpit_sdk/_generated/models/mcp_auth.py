from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_auth_kind import McpAuthKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="McpAuth")


@_attrs_define
class McpAuth:
    """How the gateway authenticates to a remote MCP server. The guest never gets the secret.

    Attributes:
        secret (str | Unset): The name of a credential service or a custom secret that holds the value.
        kind (McpAuthKind | Unset): How the value goes to the server: `bearer` (`Authorization: Bearer`), `header` (the
            header in `header`) or `basic-password`.
        header (str | Unset): The header name for the kind `header`, for example `X-Api-Key`.
        oauth (bool | Unset): Use an OAuth login on the host (`startMcpLogin`).
        client_id (str | Unset): The OAuth client ID, when the server does not register clients.
        scopes (list[str] | Unset):
    """

    secret: str | Unset = UNSET
    kind: McpAuthKind | Unset = UNSET
    header: str | Unset = UNSET
    oauth: bool | Unset = UNSET
    client_id: str | Unset = UNSET
    scopes: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        secret = self.secret

        kind: str | Unset = UNSET
        if not isinstance(self.kind, Unset):
            kind = self.kind.value

        header = self.header

        oauth = self.oauth

        client_id = self.client_id

        scopes: list[str] | Unset = UNSET
        if not isinstance(self.scopes, Unset):
            scopes = self.scopes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if secret is not UNSET:
            field_dict["secret"] = secret
        if kind is not UNSET:
            field_dict["kind"] = kind
        if header is not UNSET:
            field_dict["header"] = header
        if oauth is not UNSET:
            field_dict["oauth"] = oauth
        if client_id is not UNSET:
            field_dict["client_id"] = client_id
        if scopes is not UNSET:
            field_dict["scopes"] = scopes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        secret = d.pop("secret", UNSET)

        _kind = d.pop("kind", UNSET)
        kind: McpAuthKind | Unset
        if isinstance(_kind, Unset):
            kind = UNSET
        else:
            kind = McpAuthKind(_kind)

        header = d.pop("header", UNSET)

        oauth = d.pop("oauth", UNSET)

        client_id = d.pop("client_id", UNSET)

        scopes = cast(list[str], d.pop("scopes", UNSET))

        mcp_auth = cls(
            secret=secret,
            kind=kind,
            header=header,
            oauth=oauth,
            client_id=client_id,
            scopes=scopes,
        )

        mcp_auth.additional_properties = d
        return mcp_auth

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
