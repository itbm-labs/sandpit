from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.port_protocol import PortProtocol
from ..models.port_state import PortState
from ..types import UNSET, Unset

T = TypeVar("T", bound="Port")


@_attrs_define
class Port:
    """A guest port that the daemon publishes on a host address. The fields
    that are read-only come only in answers.

        Attributes:
            host_port (int): The host port. In a request, 0 means that the daemon selects a free host port. It is never 0 in
                an answer.
            guest_port (int): The TCP port in the guest. The guest agent connects to it on the loopback address of the
                guest.
            host_ip (str | Unset): The host address, an IPv4 or IPv6 address. The default is
                `127.0.0.1`, so only programs on the host can connect. In a
                request, `localhost` is also correct: it is `127.0.0.1`. An
                address that is not a loopback address lets other computers
                connect.
                 Default: '127.0.0.1'.
            protocol (PortProtocol | Unset):  Default: PortProtocol.TCP.
            sandbox (str | Unset): The name of the sandbox.
            state (PortState | Unset): The live state of a published port. `listening`: the host port is
                open. `stopped`: the sandbox does not run, so the host port is closed.
                `failed`: the daemon could not open the host port; `error` tells why.
            error (str | Unset): Why the daemon could not open the host port. Set only for the state `failed`.
            created_at (datetime.datetime | Unset):
            connections (int | Unset): The number of open connections through the port.
            auto (bool | Unset): True when the daemon published the port itself, because a program
                in the sandbox listens on it (`ports.auto_publish`). The daemon
                removes the port when the program or the sandbox stops. A publish
                of the same port keeps it.
    """

    host_port: int
    guest_port: int
    host_ip: str | Unset = "127.0.0.1"
    protocol: PortProtocol | Unset = PortProtocol.TCP
    sandbox: str | Unset = UNSET
    state: PortState | Unset = UNSET
    error: str | Unset = UNSET
    created_at: datetime.datetime | Unset = UNSET
    connections: int | Unset = UNSET
    auto: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        host_port = self.host_port

        guest_port = self.guest_port

        host_ip = self.host_ip

        protocol: str | Unset = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value

        sandbox = self.sandbox

        state: str | Unset = UNSET
        if not isinstance(self.state, Unset):
            state = self.state.value

        error = self.error

        created_at: str | Unset = UNSET
        if not isinstance(self.created_at, Unset):
            created_at = self.created_at.isoformat()

        connections = self.connections

        auto = self.auto

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "host_port": host_port,
                "guest_port": guest_port,
            }
        )
        if host_ip is not UNSET:
            field_dict["host_ip"] = host_ip
        if protocol is not UNSET:
            field_dict["protocol"] = protocol
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if state is not UNSET:
            field_dict["state"] = state
        if error is not UNSET:
            field_dict["error"] = error
        if created_at is not UNSET:
            field_dict["created_at"] = created_at
        if connections is not UNSET:
            field_dict["connections"] = connections
        if auto is not UNSET:
            field_dict["auto"] = auto

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        host_port = d.pop("host_port")

        guest_port = d.pop("guest_port")

        host_ip = d.pop("host_ip", UNSET)

        _protocol = d.pop("protocol", UNSET)
        protocol: PortProtocol | Unset
        if isinstance(_protocol, Unset):
            protocol = UNSET
        else:
            protocol = PortProtocol(_protocol)

        sandbox = d.pop("sandbox", UNSET)

        _state = d.pop("state", UNSET)
        state: PortState | Unset
        if isinstance(_state, Unset):
            state = UNSET
        else:
            state = PortState(_state)

        error = d.pop("error", UNSET)

        _created_at = d.pop("created_at", UNSET)
        created_at: datetime.datetime | Unset
        if isinstance(_created_at, Unset):
            created_at = UNSET
        else:
            created_at = datetime.datetime.fromisoformat(_created_at)

        connections = d.pop("connections", UNSET)

        auto = d.pop("auto", UNSET)

        port = cls(
            host_port=host_port,
            guest_port=guest_port,
            host_ip=host_ip,
            protocol=protocol,
            sandbox=sandbox,
            state=state,
            error=error,
            created_at=created_at,
            connections=connections,
            auto=auto,
        )

        port.additional_properties = d
        return port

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
