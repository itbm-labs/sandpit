from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.credential_sandbox_restart import CredentialSandboxRestart

T = TypeVar("T", bound="CredentialSandbox")


@_attrs_define
class CredentialSandbox:
    """A running sandbox that uses a credential that changed. The gateway
    uses a new value at once. A credential that is new for the sandbox
    also needs guest variables or credential files. The daemon gives
    them to the sandbox, and each process that starts later has them.

        Attributes:
            name (str):
            restart (CredentialSandboxRestart): `none`: the agent can use the credential now. `agent`: the agent
                runs since before the change. End the agent and start it again:
                the sandbox can run on. `sandbox`: only the next start of the
                sandbox gives the credential to the agent.
    """

    name: str
    restart: CredentialSandboxRestart
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        restart = self.restart.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "restart": restart,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        restart = CredentialSandboxRestart(d.pop("restart"))

        credential_sandbox = cls(
            name=name,
            restart=restart,
        )

        credential_sandbox.additional_properties = d
        return credential_sandbox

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
