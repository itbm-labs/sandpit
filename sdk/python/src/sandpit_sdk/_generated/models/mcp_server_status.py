from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_server_status_state import McpServerStatusState
from ..models.mcp_transport import McpTransport
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.mcp_server_result import McpServerResult


T = TypeVar("T", bound="McpServerStatus")


@_attrs_define
class McpServerStatus:
    """
    Attributes:
        name (str):
        scope (str):
        transport (McpTransport): `http`: Streamable HTTP. `sse`: the old HTTP with server-sent events. `stdio`: a local
            program in a helper sandbox.
        state (McpServerStatusState):
        tools (int): The number of tools that agents can use.
        error (str | Unset):
        helper (str | Unset): The name of the helper sandbox of a `stdio` server.
        last_call_at (datetime.datetime | Unset):
        last_result (McpServerResult | Unset): The last known result of an MCP server in a sandbox. The error can
            come from the server, so it is untrusted. The daemon forgets the
            result when the sandbox stops, when the definition changes and when
            the daemon stops.
    """

    name: str
    scope: str
    transport: McpTransport
    state: McpServerStatusState
    tools: int
    error: str | Unset = UNSET
    helper: str | Unset = UNSET
    last_call_at: datetime.datetime | Unset = UNSET
    last_result: McpServerResult | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        scope = self.scope

        transport = self.transport.value

        state = self.state.value

        tools = self.tools

        error = self.error

        helper = self.helper

        last_call_at: str | Unset = UNSET
        if not isinstance(self.last_call_at, Unset):
            last_call_at = self.last_call_at.isoformat()

        last_result: dict[str, Any] | Unset = UNSET
        if not isinstance(self.last_result, Unset):
            last_result = self.last_result.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "scope": scope,
                "transport": transport,
                "state": state,
                "tools": tools,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if helper is not UNSET:
            field_dict["helper"] = helper
        if last_call_at is not UNSET:
            field_dict["last_call_at"] = last_call_at
        if last_result is not UNSET:
            field_dict["last_result"] = last_result

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mcp_server_result import McpServerResult  # noqa: PLC0415

        d = dict(src_dict)
        name = d.pop("name")

        scope = d.pop("scope")

        transport = McpTransport(d.pop("transport"))

        state = McpServerStatusState(d.pop("state"))

        tools = d.pop("tools")

        error = d.pop("error", UNSET)

        helper = d.pop("helper", UNSET)

        _last_call_at = d.pop("last_call_at", UNSET)
        last_call_at: datetime.datetime | Unset
        if isinstance(_last_call_at, Unset):
            last_call_at = UNSET
        else:
            last_call_at = datetime.datetime.fromisoformat(_last_call_at)

        _last_result = d.pop("last_result", UNSET)
        last_result: McpServerResult | Unset
        if isinstance(_last_result, Unset):
            last_result = UNSET
        else:
            last_result = McpServerResult.from_dict(_last_result)

        mcp_server_status = cls(
            name=name,
            scope=scope,
            transport=transport,
            state=state,
            tools=tools,
            error=error,
            helper=helper,
            last_call_at=last_call_at,
            last_result=last_result,
        )

        mcp_server_status.additional_properties = d
        return mcp_server_status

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
