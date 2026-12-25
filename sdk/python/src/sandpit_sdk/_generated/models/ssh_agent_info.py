from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.ssh_key import SSHKey


T = TypeVar("T", bound="SSHAgentInfo")


@_attrs_define
class SSHAgentInfo:
    """The SSH agent of the host that the daemon forwards to sandboxes.

    Attributes:
        available (bool): True when the daemon found an SSH agent socket that passes its checks and answers.
        socket (str | Unset): The path of the agent socket.
        source (str | Unset): How the daemon found the socket, for example from `ssh_agent.socket` in the settings or
            from its fixed list of sockets.
        error (str | Unset): Why the agent is not available.
        keys (list[SSHKey] | Unset): The public keys of the agent.
    """

    available: bool
    socket: str | Unset = UNSET
    source: str | Unset = UNSET
    error: str | Unset = UNSET
    keys: list[SSHKey] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        available = self.available

        socket = self.socket

        source = self.source

        error = self.error

        keys: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.keys, Unset):
            keys = []
            for keys_item_data in self.keys:
                keys_item = keys_item_data.to_dict()
                keys.append(keys_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "available": available,
            }
        )
        if socket is not UNSET:
            field_dict["socket"] = socket
        if source is not UNSET:
            field_dict["source"] = source
        if error is not UNSET:
            field_dict["error"] = error
        if keys is not UNSET:
            field_dict["keys"] = keys

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.ssh_key import SSHKey  # noqa: PLC0415

        d = dict(src_dict)
        available = d.pop("available")

        socket = d.pop("socket", UNSET)

        source = d.pop("source", UNSET)

        error = d.pop("error", UNSET)

        _keys = d.pop("keys", UNSET)
        keys: list[SSHKey] | Unset = UNSET
        if _keys is not UNSET:
            keys = []
            for keys_item_data in _keys:
                keys_item = SSHKey.from_dict(keys_item_data)

                keys.append(keys_item)

        ssh_agent_info = cls(
            available=available,
            socket=socket,
            source=source,
            error=error,
            keys=keys,
        )

        ssh_agent_info.additional_properties = d
        return ssh_agent_info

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
