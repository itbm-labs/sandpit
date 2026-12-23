from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SSHEndpoint")


@_attrs_define
class SSHEndpoint:
    """The SSH server in the guest agent of a sandbox.

    Attributes:
        sandbox (str): The sandbox name.
        user (str): The default SSH user, the agent user.
        users (list[str]): The user names that the SSH server accepts, for example the agent user and `root`.
        host_key (str): The public host key, for example `ssh-ed25519 AAAA...`.
        host_key_fingerprint (str): The fingerprint of the host key, as `SHA256:...`.
        running (bool):
        workdir (str | Unset): The guest folder where the agent starts.
    """

    sandbox: str
    user: str
    users: list[str]
    host_key: str
    host_key_fingerprint: str
    running: bool
    workdir: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sandbox = self.sandbox

        user = self.user

        users = self.users

        host_key = self.host_key

        host_key_fingerprint = self.host_key_fingerprint

        running = self.running

        workdir = self.workdir

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "sandbox": sandbox,
                "user": user,
                "users": users,
                "host_key": host_key,
                "host_key_fingerprint": host_key_fingerprint,
                "running": running,
            }
        )
        if workdir is not UNSET:
            field_dict["workdir"] = workdir

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        sandbox = d.pop("sandbox")

        user = d.pop("user")

        users = cast(list[str], d.pop("users"))

        host_key = d.pop("host_key")

        host_key_fingerprint = d.pop("host_key_fingerprint")

        running = d.pop("running")

        workdir = d.pop("workdir", UNSET)

        ssh_endpoint = cls(
            sandbox=sandbox,
            user=user,
            users=users,
            host_key=host_key,
            host_key_fingerprint=host_key_fingerprint,
            running=running,
            workdir=workdir,
        )

        ssh_endpoint.additional_properties = d
        return ssh_endpoint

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
