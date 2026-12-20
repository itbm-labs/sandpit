from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="McpTool")


@_attrs_define
class McpTool:
    """A tool of an MCP server. The name and the description come from the server, so they are untrusted.

    Attributes:
        server (str): The server, as `<scope>/<name>`.
        name (str): The tool name that the agent sees, with the prefix of the server.
        allowed (bool): False when `tools_allow` or `tools_deny` blocks the tool.
        upstream_name (str | Unset): The tool name of the server.
        description (str | Unset):
    """

    server: str
    name: str
    allowed: bool
    upstream_name: str | Unset = UNSET
    description: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        server = self.server

        name = self.name

        allowed = self.allowed

        upstream_name = self.upstream_name

        description = self.description

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "server": server,
                "name": name,
                "allowed": allowed,
            }
        )
        if upstream_name is not UNSET:
            field_dict["upstream_name"] = upstream_name
        if description is not UNSET:
            field_dict["description"] = description

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        server = d.pop("server")

        name = d.pop("name")

        allowed = d.pop("allowed")

        upstream_name = d.pop("upstream_name", UNSET)

        description = d.pop("description", UNSET)

        mcp_tool = cls(
            server=server,
            name=name,
            allowed=allowed,
            upstream_name=upstream_name,
            description=description,
        )

        mcp_tool.additional_properties = d
        return mcp_tool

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
