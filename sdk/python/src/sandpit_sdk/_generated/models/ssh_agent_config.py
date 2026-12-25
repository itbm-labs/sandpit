from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SSHAgentConfig")


@_attrs_define
class SSHAgentConfig:
    """SSH agent forwarding for a sandbox. The settings are fixed when the
    sandbox is created. The guest gets `SSH_AUTH_SOCK`, and sees only the
    keys in `keys`. The private keys stay in the agent of the host.

        Attributes:
            enabled (bool | Unset): Forward the SSH agent of the host. With `enabled`, `keys` must have at least one key.
                Default: False.
            keys (list[str] | Unset): The keys that the guest can use: a `SHA256:` fingerprint or the exact comment of a
                key.
            confirm (bool | Unset): Ask for an `ssh-sign` approval before each signature. With no answer before the timeout,
                the daemon refuses the signature. Default: True.
    """

    enabled: bool | Unset = False
    keys: list[str] | Unset = UNSET
    confirm: bool | Unset = True
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        keys: list[str] | Unset = UNSET
        if not isinstance(self.keys, Unset):
            keys = self.keys

        confirm = self.confirm

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if keys is not UNSET:
            field_dict["keys"] = keys
        if confirm is not UNSET:
            field_dict["confirm"] = confirm

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled", UNSET)

        keys = cast(list[str], d.pop("keys", UNSET))

        confirm = d.pop("confirm", UNSET)

        ssh_agent_config = cls(
            enabled=enabled,
            keys=keys,
            confirm=confirm,
        )

        ssh_agent_config.additional_properties = d
        return ssh_agent_config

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
