from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.mcp_server_status import McpServerStatus
    from ..models.mcp_tool import McpTool


T = TypeVar("T", bound="SandboxMcp")


@_attrs_define
class SandboxMcp:
    """
    Attributes:
        gateway_url (str): The address of the gateway in the guest, `http://mcp.sandpit.internal:8811/mcp`.
        enabled (bool): True when the sandbox has the MCP gateway.
        servers (list[McpServerStatus]):
        tools (list[McpTool] | Unset): The tools of the servers. Set only with `tools`.
    """

    gateway_url: str
    enabled: bool
    servers: list[McpServerStatus]
    tools: list[McpTool] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        gateway_url = self.gateway_url

        enabled = self.enabled

        servers = []
        for servers_item_data in self.servers:
            servers_item = servers_item_data.to_dict()
            servers.append(servers_item)

        tools: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.tools, Unset):
            tools = []
            for tools_item_data in self.tools:
                tools_item = tools_item_data.to_dict()
                tools.append(tools_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "gateway_url": gateway_url,
                "enabled": enabled,
                "servers": servers,
            }
        )
        if tools is not UNSET:
            field_dict["tools"] = tools

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mcp_server_status import McpServerStatus  # noqa: PLC0415
        from ..models.mcp_tool import McpTool  # noqa: PLC0415

        d = dict(src_dict)
        gateway_url = d.pop("gateway_url")

        enabled = d.pop("enabled")

        servers = []
        _servers = d.pop("servers")
        for servers_item_data in _servers:
            servers_item = McpServerStatus.from_dict(servers_item_data)

            servers.append(servers_item)

        _tools = d.pop("tools", UNSET)
        tools: list[McpTool] | Unset = UNSET
        if _tools is not UNSET:
            tools = []
            for tools_item_data in _tools:
                tools_item = McpTool.from_dict(tools_item_data)

                tools.append(tools_item)

        sandbox_mcp = cls(
            gateway_url=gateway_url,
            enabled=enabled,
            servers=servers,
            tools=tools,
        )

        sandbox_mcp.additional_properties = d
        return sandbox_mcp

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
