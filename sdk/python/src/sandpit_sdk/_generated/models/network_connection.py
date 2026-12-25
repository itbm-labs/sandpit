from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.path_type import PathType
from ..types import UNSET, Unset

T = TypeVar("T", bound="NetworkConnection")


@_attrs_define
class NetworkConnection:
    """An open connection of a sandbox, or an HTTP request that runs. The
    host name, the method and the path come from the sandbox.

        Attributes:
            started_at (datetime.datetime):
            sandbox (str):
            host (str): The host name, or the address when the gateway does not know the name.
            port (int):
            path_type (PathType): How the connection reached the gateway. `mirror` is a request of the
                guest to the registry mirror (`registry.sandpit.internal:5000`).
                `mcp` is a record of the MCP gateway: a connection of the daemon to
                a remote MCP server for the sandbox, or a record of the kind
                `mcp-call` for a tool call, a prompt or a resource read. A guest
                request to `mcp.sandpit.internal:8811` itself gets no record. A
                refused one has the path type `tcp` or `forward`. `host-port` is a
                connection from a guest port to a host port of a kit
                (`host-port@1`). `udp` is dropped UDP packets other than DNS, and
                `icmp` is dropped ICMP echo requests (`ping`).
            rule_id (str): The rule that allowed the connection, or a built-in ID.
            bytes_sent (int): The bytes from the sandbox until now.
            bytes_received (int): The bytes to the sandbox until now.
            duration_ms (int): The time since the start.
            ip (str | Unset): The address of the server. It is not set when the gateway does not know it.
            method (str | Unset): The HTTP method. Set only for a request.
            path (str | Unset): The HTTP path. Set only for a request.
    """

    started_at: datetime.datetime
    sandbox: str
    host: str
    port: int
    path_type: PathType
    rule_id: str
    bytes_sent: int
    bytes_received: int
    duration_ms: int
    ip: str | Unset = UNSET
    method: str | Unset = UNSET
    path: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        started_at = self.started_at.isoformat()

        sandbox = self.sandbox

        host = self.host

        port = self.port

        path_type = self.path_type.value

        rule_id = self.rule_id

        bytes_sent = self.bytes_sent

        bytes_received = self.bytes_received

        duration_ms = self.duration_ms

        ip = self.ip

        method = self.method

        path = self.path

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "started_at": started_at,
                "sandbox": sandbox,
                "host": host,
                "port": port,
                "path_type": path_type,
                "rule_id": rule_id,
                "bytes_sent": bytes_sent,
                "bytes_received": bytes_received,
                "duration_ms": duration_ms,
            }
        )
        if ip is not UNSET:
            field_dict["ip"] = ip
        if method is not UNSET:
            field_dict["method"] = method
        if path is not UNSET:
            field_dict["path"] = path

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        sandbox = d.pop("sandbox")

        host = d.pop("host")

        port = d.pop("port")

        path_type = PathType(d.pop("path_type"))

        rule_id = d.pop("rule_id")

        bytes_sent = d.pop("bytes_sent")

        bytes_received = d.pop("bytes_received")

        duration_ms = d.pop("duration_ms")

        ip = d.pop("ip", UNSET)

        method = d.pop("method", UNSET)

        path = d.pop("path", UNSET)

        network_connection = cls(
            started_at=started_at,
            sandbox=sandbox,
            host=host,
            port=port,
            path_type=path_type,
            rule_id=rule_id,
            bytes_sent=bytes_sent,
            bytes_received=bytes_received,
            duration_ms=duration_ms,
            ip=ip,
            method=method,
            path=path,
        )

        network_connection.additional_properties = d
        return network_connection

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
