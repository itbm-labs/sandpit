from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_server_result_state import McpServerResultState
from ..types import UNSET, Unset

T = TypeVar("T", bound="McpServerResult")


@_attrs_define
class McpServerResult:
    """The last known result of an MCP server in a sandbox. The error can
    come from the server, so it is untrusted. The daemon forgets the
    result when the sandbox stops, when the definition changes and when
    the daemon stops.

        Attributes:
            state (McpServerResultState):
            tools (int): The number of tools that agents can use.
            at (datetime.datetime): The time of the result.
            error (str | Unset):
    """

    state: McpServerResultState
    tools: int
    at: datetime.datetime
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        state = self.state.value

        tools = self.tools

        at = self.at.isoformat()

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "state": state,
                "tools": tools,
                "at": at,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        state = McpServerResultState(d.pop("state"))

        tools = d.pop("tools")

        at = datetime.datetime.fromisoformat(d.pop("at"))

        error = d.pop("error", UNSET)

        mcp_server_result = cls(
            state=state,
            tools=tools,
            at=at,
            error=error,
        )

        mcp_server_result.additional_properties = d
        return mcp_server_result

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
