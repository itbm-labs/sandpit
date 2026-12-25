from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_install import AgentInstall


T = TypeVar("T", bound="AgentBuild")


@_attrs_define
class AgentBuild:
    """How the daemon makes the template of an agent file at the first use.

    Attributes:
        install (list[AgentInstall]): The shell lines that install the agent, in this order.
        base (str | Unset): The base image of the agent file. Not set when the file has none.
        hosts (list[str] | Unset): The host patterns that the build can reach, in addition to the network policy.
    """

    install: list[AgentInstall]
    base: str | Unset = UNSET
    hosts: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        install = []
        for install_item_data in self.install:
            install_item = install_item_data.to_dict()
            install.append(install_item)

        base = self.base

        hosts: list[str] | Unset = UNSET
        if not isinstance(self.hosts, Unset):
            hosts = self.hosts

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "install": install,
            }
        )
        if base is not UNSET:
            field_dict["base"] = base
        if hosts is not UNSET:
            field_dict["hosts"] = hosts

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_install import AgentInstall  # noqa: PLC0415

        d = dict(src_dict)
        install = []
        _install = d.pop("install")
        for install_item_data in _install:
            install_item = AgentInstall.from_dict(install_item_data)

            install.append(install_item)

        base = d.pop("base", UNSET)

        hosts = cast(list[str], d.pop("hosts", UNSET))

        agent_build = cls(
            install=install,
            base=base,
            hosts=hosts,
        )

        agent_build.additional_properties = d
        return agent_build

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
