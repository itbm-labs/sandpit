from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_o_auth_origin import SecretOAuthOrigin
from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretOAuth")


@_attrs_define
class SecretOAuth:
    """The OAuth record of a secret. The tokens stay on the host, and no field has a token.

    Attributes:
        provider (str): The OAuth provider, for example `anthropic`, `openai` or `google`.
        origin (SecretOAuthOrigin): `host`: a login with `sandpit secret login`. `sandbox`: a login of the agent in the
            sandbox.
        needs_login (bool): True when the tokens do not work any more. Sign in again.
        expires_at (datetime.datetime | Unset): The time when the access token expires. The daemon refreshes it on the
            host.
        refreshed_at (datetime.datetime | Unset):
        account_email (str | Unset):
    """

    provider: str
    origin: SecretOAuthOrigin
    needs_login: bool
    expires_at: datetime.datetime | Unset = UNSET
    refreshed_at: datetime.datetime | Unset = UNSET
    account_email: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        provider = self.provider

        origin = self.origin.value

        needs_login = self.needs_login

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        refreshed_at: str | Unset = UNSET
        if not isinstance(self.refreshed_at, Unset):
            refreshed_at = self.refreshed_at.isoformat()

        account_email = self.account_email

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "provider": provider,
                "origin": origin,
                "needs_login": needs_login,
            }
        )
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if refreshed_at is not UNSET:
            field_dict["refreshed_at"] = refreshed_at
        if account_email is not UNSET:
            field_dict["account_email"] = account_email

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider = d.pop("provider")

        origin = SecretOAuthOrigin(d.pop("origin"))

        needs_login = d.pop("needs_login")

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        _refreshed_at = d.pop("refreshed_at", UNSET)
        refreshed_at: datetime.datetime | Unset
        if isinstance(_refreshed_at, Unset):
            refreshed_at = UNSET
        else:
            refreshed_at = datetime.datetime.fromisoformat(_refreshed_at)

        account_email = d.pop("account_email", UNSET)

        secret_o_auth = cls(
            provider=provider,
            origin=origin,
            needs_login=needs_login,
            expires_at=expires_at,
            refreshed_at=refreshed_at,
            account_email=account_email,
        )

        secret_o_auth.additional_properties = d
        return secret_o_auth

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
