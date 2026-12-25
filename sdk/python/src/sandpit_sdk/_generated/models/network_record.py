from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.network_record_decision import NetworkRecordDecision
from ..models.path_type import PathType
from ..types import UNSET, Unset

T = TypeVar("T", bound="NetworkRecord")


@_attrs_define
class NetworkRecord:
    """A decision about a connection, a request or a DNS query. For a sandbox
    that makes the same denied connection again and again, the log has the
    first records of each minute, and then one summary record with
    `count`. A summary record has `ip`, `method`, `path` and `status`
    only when they are the same in all the records that it stands for.

        Attributes:
            time (datetime.datetime):
            sandbox (str):
            host (str): The host name. `*` in a summary record for more than one host.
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
            decision (NetworkRecordDecision):
            rule_id (str):
            ip (str | Unset):
            reason (str | Unset):
            kind (str | Unset): `network`, or `credential-misuse` for a blocked secret.
            bytes_sent (int | Unset):
            bytes_received (int | Unset):
            duration_ms (int | Unset):
            method (str | Unset):
            path (str | Unset):
            status (int | Unset):
            count (int | Unset): The number of records that this summary record stands for. A record
                with no `count` is one decision.
            since (datetime.datetime | Unset): The time of the first record that a summary record stands for.
            mcp_server (str | Unset): The MCP server of an `mcp` record, as `<scope>/<name>`.
            mcp_tool (str | Unset): The tool of a `tools/call` request of an `mcp` record.
            mcp_method (str | Unset): The MCP method of an `mcp` record, for example `tools/call`.
    """

    time: datetime.datetime
    sandbox: str
    host: str
    port: int
    path_type: PathType
    decision: NetworkRecordDecision
    rule_id: str
    ip: str | Unset = UNSET
    reason: str | Unset = UNSET
    kind: str | Unset = UNSET
    bytes_sent: int | Unset = UNSET
    bytes_received: int | Unset = UNSET
    duration_ms: int | Unset = UNSET
    method: str | Unset = UNSET
    path: str | Unset = UNSET
    status: int | Unset = UNSET
    count: int | Unset = UNSET
    since: datetime.datetime | Unset = UNSET
    mcp_server: str | Unset = UNSET
    mcp_tool: str | Unset = UNSET
    mcp_method: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        time = self.time.isoformat()

        sandbox = self.sandbox

        host = self.host

        port = self.port

        path_type = self.path_type.value

        decision = self.decision.value

        rule_id = self.rule_id

        ip = self.ip

        reason = self.reason

        kind = self.kind

        bytes_sent = self.bytes_sent

        bytes_received = self.bytes_received

        duration_ms = self.duration_ms

        method = self.method

        path = self.path

        status = self.status

        count = self.count

        since: str | Unset = UNSET
        if not isinstance(self.since, Unset):
            since = self.since.isoformat()

        mcp_server = self.mcp_server

        mcp_tool = self.mcp_tool

        mcp_method = self.mcp_method

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "time": time,
                "sandbox": sandbox,
                "host": host,
                "port": port,
                "path_type": path_type,
                "decision": decision,
                "rule_id": rule_id,
            }
        )
        if ip is not UNSET:
            field_dict["ip"] = ip
        if reason is not UNSET:
            field_dict["reason"] = reason
        if kind is not UNSET:
            field_dict["kind"] = kind
        if bytes_sent is not UNSET:
            field_dict["bytes_sent"] = bytes_sent
        if bytes_received is not UNSET:
            field_dict["bytes_received"] = bytes_received
        if duration_ms is not UNSET:
            field_dict["duration_ms"] = duration_ms
        if method is not UNSET:
            field_dict["method"] = method
        if path is not UNSET:
            field_dict["path"] = path
        if status is not UNSET:
            field_dict["status"] = status
        if count is not UNSET:
            field_dict["count"] = count
        if since is not UNSET:
            field_dict["since"] = since
        if mcp_server is not UNSET:
            field_dict["mcp_server"] = mcp_server
        if mcp_tool is not UNSET:
            field_dict["mcp_tool"] = mcp_tool
        if mcp_method is not UNSET:
            field_dict["mcp_method"] = mcp_method

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        time = datetime.datetime.fromisoformat(d.pop("time"))

        sandbox = d.pop("sandbox")

        host = d.pop("host")

        port = d.pop("port")

        path_type = PathType(d.pop("path_type"))

        decision = NetworkRecordDecision(d.pop("decision"))

        rule_id = d.pop("rule_id")

        ip = d.pop("ip", UNSET)

        reason = d.pop("reason", UNSET)

        kind = d.pop("kind", UNSET)

        bytes_sent = d.pop("bytes_sent", UNSET)

        bytes_received = d.pop("bytes_received", UNSET)

        duration_ms = d.pop("duration_ms", UNSET)

        method = d.pop("method", UNSET)

        path = d.pop("path", UNSET)

        status = d.pop("status", UNSET)

        count = d.pop("count", UNSET)

        _since = d.pop("since", UNSET)
        since: datetime.datetime | Unset
        if isinstance(_since, Unset):
            since = UNSET
        else:
            since = datetime.datetime.fromisoformat(_since)

        mcp_server = d.pop("mcp_server", UNSET)

        mcp_tool = d.pop("mcp_tool", UNSET)

        mcp_method = d.pop("mcp_method", UNSET)

        network_record = cls(
            time=time,
            sandbox=sandbox,
            host=host,
            port=port,
            path_type=path_type,
            decision=decision,
            rule_id=rule_id,
            ip=ip,
            reason=reason,
            kind=kind,
            bytes_sent=bytes_sent,
            bytes_received=bytes_received,
            duration_ms=duration_ms,
            method=method,
            path=path,
            status=status,
            count=count,
            since=since,
            mcp_server=mcp_server,
            mcp_tool=mcp_tool,
            mcp_method=mcp_method,
        )

        network_record.additional_properties = d
        return network_record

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
