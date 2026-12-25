from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_kind import SecretKind
from ..models.secret_place import SecretPlace
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.credential_sandbox import CredentialSandbox
    from ..models.secret_o_auth import SecretOAuth
    from ..models.secret_status import SecretStatus


T = TypeVar("T", bound="Secret")


@_attrs_define
class Secret:
    """
    Attributes:
        scope (str): `global`: the secret is for all sandboxes. The name of a sandbox:
            the secret is only for that sandbox. `account_<name>`: the secret
            is only for the sandboxes that use the account (see
            `SandboxCreate.accounts`).
        name (str):
        kind (SecretKind):
        hosts (list[str] | Unset):
        places (list[SecretPlace] | Unset): The places of a request where the value of a custom secret goes. Set only
            for a custom secret.
        env (list[str] | Unset): The guest variables that hold the placeholder of the secret.
        updated_at (datetime.datetime | Unset):
        store (str | Unset): `keychain`, `file`, `file+systemd-creds`, or `file+dpapi` on Windows. `helper:<name>` for a
            secret that a credential helper gives.
        oauth (SecretOAuth | Unset): The OAuth record of a secret. The tokens stay on the host, and no field has a
            token.
        helper (str | Unset): The name of the credential helper that gives the value. Set only for a helper secret.
        status (SecretStatus | Unset): What the daemon knows about the value of a secret. It is not set when
            the daemon knows nothing. The daemon keeps it in memory only.
        warnings (list[str] | Unset): Problems of the new value, for example a value that looks like the key of another
            service. Only the answer to a change has them.
        sandboxes (list[CredentialSandbox] | Unset): The running sandboxes that use the secret, and what each of them
            needs. The answer of a `PUT` always has it.
    """

    scope: str
    name: str
    kind: SecretKind
    hosts: list[str] | Unset = UNSET
    places: list[SecretPlace] | Unset = UNSET
    env: list[str] | Unset = UNSET
    updated_at: datetime.datetime | Unset = UNSET
    store: str | Unset = UNSET
    oauth: SecretOAuth | Unset = UNSET
    helper: str | Unset = UNSET
    status: SecretStatus | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    sandboxes: list[CredentialSandbox] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        scope = self.scope

        name = self.name

        kind = self.kind.value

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

        updated_at: str | Unset = UNSET
        if not isinstance(self.updated_at, Unset):
            updated_at = self.updated_at.isoformat()

        store = self.store

        oauth: dict[str, Any] | Unset = UNSET
        if not isinstance(self.oauth, Unset):
            oauth = self.oauth.to_dict()

        helper = self.helper

        status: dict[str, Any] | Unset = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.to_dict()

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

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
                "scope": scope,
                "name": name,
                "kind": kind,
            }
        )
        if hosts is not UNSET:
            field_dict["hosts"] = hosts
        if places is not UNSET:
            field_dict["places"] = places
        if env is not UNSET:
            field_dict["env"] = env
        if updated_at is not UNSET:
            field_dict["updated_at"] = updated_at
        if store is not UNSET:
            field_dict["store"] = store
        if oauth is not UNSET:
            field_dict["oauth"] = oauth
        if helper is not UNSET:
            field_dict["helper"] = helper
        if status is not UNSET:
            field_dict["status"] = status
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if sandboxes is not UNSET:
            field_dict["sandboxes"] = sandboxes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.credential_sandbox import CredentialSandbox  # noqa: PLC0415
        from ..models.secret_o_auth import SecretOAuth  # noqa: PLC0415
        from ..models.secret_status import SecretStatus  # noqa: PLC0415

        d = dict(src_dict)
        scope = d.pop("scope")

        name = d.pop("name")

        kind = SecretKind(d.pop("kind"))

        hosts = cast(list[str], d.pop("hosts", UNSET))

        _places = d.pop("places", UNSET)
        places: list[SecretPlace] | Unset = UNSET
        if _places is not UNSET:
            places = []
            for places_item_data in _places:
                places_item = SecretPlace(places_item_data)

                places.append(places_item)

        env = cast(list[str], d.pop("env", UNSET))

        _updated_at = d.pop("updated_at", UNSET)
        updated_at: datetime.datetime | Unset
        if isinstance(_updated_at, Unset):
            updated_at = UNSET
        else:
            updated_at = datetime.datetime.fromisoformat(_updated_at)

        store = d.pop("store", UNSET)

        _oauth = d.pop("oauth", UNSET)
        oauth: SecretOAuth | Unset
        if isinstance(_oauth, Unset):
            oauth = UNSET
        else:
            oauth = SecretOAuth.from_dict(_oauth)

        helper = d.pop("helper", UNSET)

        _status = d.pop("status", UNSET)
        status: SecretStatus | Unset
        if isinstance(_status, Unset):
            status = UNSET
        else:
            status = SecretStatus.from_dict(_status)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        _sandboxes = d.pop("sandboxes", UNSET)
        sandboxes: list[CredentialSandbox] | Unset = UNSET
        if _sandboxes is not UNSET:
            sandboxes = []
            for sandboxes_item_data in _sandboxes:
                sandboxes_item = CredentialSandbox.from_dict(sandboxes_item_data)

                sandboxes.append(sandboxes_item)

        secret = cls(
            scope=scope,
            name=name,
            kind=kind,
            hosts=hosts,
            places=places,
            env=env,
            updated_at=updated_at,
            store=store,
            oauth=oauth,
            helper=helper,
            status=status,
            warnings=warnings,
            sandboxes=sandboxes,
        )

        secret.additional_properties = d
        return secret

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
