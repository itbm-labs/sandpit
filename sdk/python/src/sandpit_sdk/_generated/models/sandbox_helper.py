from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_helper_kind import SandboxHelperKind

T = TypeVar("T", bound="SandboxHelper")


@_attrs_define
class SandboxHelper:
    """Set only for a helper sandbox that the daemon made.

    Attributes:
        kind (SandboxHelperKind): `mcp`: the helper runs a local MCP server. `build`: the helper makes the template of
            an agent file, and the daemon removes it after that.
        parent (str): The name of the sandbox that uses the helper.
        server (str): The MCP server, as `<scope>/<name>`. Empty for the kind `build`.
    """

    kind: SandboxHelperKind
    parent: str
    server: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kind = self.kind.value

        parent = self.parent

        server = self.server

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kind": kind,
                "parent": parent,
                "server": server,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        kind = SandboxHelperKind(d.pop("kind"))

        parent = d.pop("parent")

        server = d.pop("server")

        sandbox_helper = cls(
            kind=kind,
            parent=parent,
            server=server,
        )

        sandbox_helper.additional_properties = d
        return sandbox_helper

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
