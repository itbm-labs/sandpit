from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_login_method import SecretLoginMethod
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.credential_sandbox import CredentialSandbox


T = TypeVar("T", bound="SecretLogin")


@_attrs_define
class SecretLogin:
    """An OAuth login on the host. No field has a token.

    Attributes:
        method (SecretLoginMethod): How an OAuth login gets the answer of the provider. `browser`: the
            browser of the host goes back to a loopback address of the daemon.
            `manual`: you copy a code from the browser. `device`: you type a
            code on a page of the provider.
        scope (str): `global`, or the name of a sandbox.
        service (str):
        authorize_url (str | Unset): The URL to open in a browser (`browser` and `manual`).
        redirect_uri (str | Unset): The address that gets the answer of the provider.
        user_code (str | Unset): The code to type on the verification page (`device`).
        verification_uri (str | Unset): The page where you type `user_code` (`device`).
        expires_at (datetime.datetime | Unset): The time when the login stops if it is not complete.
        account_email (str | Unset): The email address of the account. Set when the login is complete.
        sandboxes (list[CredentialSandbox] | Unset): The running sandboxes that use the login, and what each of them
            needs. Set when the login is complete.
    """

    method: SecretLoginMethod
    scope: str
    service: str
    authorize_url: str | Unset = UNSET
    redirect_uri: str | Unset = UNSET
    user_code: str | Unset = UNSET
    verification_uri: str | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    account_email: str | Unset = UNSET
    sandboxes: list[CredentialSandbox] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        method = self.method.value

        scope = self.scope

        service = self.service

        authorize_url = self.authorize_url

        redirect_uri = self.redirect_uri

        user_code = self.user_code

        verification_uri = self.verification_uri

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        account_email = self.account_email

        sandboxes: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.sandboxes, Unset):
            sandboxes = []
            for sandboxes_item_data in self.sandboxes:
                sandboxes_item = sandboxes_item_data.to_dict()
                sandboxes.append(sandboxes_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "method": method,
                "scope": scope,
                "service": service,
            }
        )
        if authorize_url is not UNSET:
            field_dict["authorize_url"] = authorize_url
        if redirect_uri is not UNSET:
            field_dict["redirect_uri"] = redirect_uri
        if user_code is not UNSET:
            field_dict["user_code"] = user_code
        if verification_uri is not UNSET:
            field_dict["verification_uri"] = verification_uri
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if account_email is not UNSET:
            field_dict["account_email"] = account_email
        if sandboxes is not UNSET:
            field_dict["sandboxes"] = sandboxes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.credential_sandbox import CredentialSandbox  # noqa: PLC0415

        d = dict(src_dict)
        method = SecretLoginMethod(d.pop("method"))

        scope = d.pop("scope")

        service = d.pop("service")

        authorize_url = d.pop("authorize_url", UNSET)

        redirect_uri = d.pop("redirect_uri", UNSET)

        user_code = d.pop("user_code", UNSET)

        verification_uri = d.pop("verification_uri", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        account_email = d.pop("account_email", UNSET)

        _sandboxes = d.pop("sandboxes", UNSET)
        sandboxes: list[CredentialSandbox] | Unset = UNSET
        if _sandboxes is not UNSET:
            sandboxes = []
            for sandboxes_item_data in _sandboxes:
                sandboxes_item = CredentialSandbox.from_dict(sandboxes_item_data)

                sandboxes.append(sandboxes_item)

        secret_login = cls(
            method=method,
            scope=scope,
            service=service,
            authorize_url=authorize_url,
            redirect_uri=redirect_uri,
            user_code=user_code,
            verification_uri=verification_uri,
            expires_at=expires_at,
            account_email=account_email,
            sandboxes=sandboxes,
        )

        secret_login.additional_properties = d
        return secret_login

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
