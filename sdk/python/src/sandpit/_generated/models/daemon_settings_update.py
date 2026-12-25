from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.daemon_settings_update_agent_config import DaemonSettingsUpdateAgentConfig
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.resources import Resources


T = TypeVar("T", bound="DaemonSettingsUpdate")


@_attrs_define
class DaemonSettingsUpdate:
    """
    Attributes:
        backend (str | Unset): The default backend: `auto`, `gvisor`, `libkrun`, `vz`, `openvmm` or `microvm`.
        resources (Resources | Unset):
        mcp_gateway (bool | Unset): Turn the MCP gateway of new sandboxes on or off (`mcp.gateway`).
        agent_config (DaemonSettingsUpdateAgentConfig | Unset): `share` gives the sandboxes the configuration files of
            the user for the agent, read-only (`agent_config`). `off` does not.
    """

    backend: str | Unset = UNSET
    resources: Resources | Unset = UNSET
    mcp_gateway: bool | Unset = UNSET
    agent_config: DaemonSettingsUpdateAgentConfig | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        backend = self.backend

        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        mcp_gateway = self.mcp_gateway

        agent_config: str | Unset = UNSET
        if not isinstance(self.agent_config, Unset):
            agent_config = self.agent_config.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if backend is not UNSET:
            field_dict["backend"] = backend
        if resources is not UNSET:
            field_dict["resources"] = resources
        if mcp_gateway is not UNSET:
            field_dict["mcp_gateway"] = mcp_gateway
        if agent_config is not UNSET:
            field_dict["agent_config"] = agent_config

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.resources import Resources  # noqa: PLC0415

        d = dict(src_dict)
        backend = d.pop("backend", UNSET)

        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        mcp_gateway = d.pop("mcp_gateway", UNSET)

        _agent_config = d.pop("agent_config", UNSET)
        agent_config: DaemonSettingsUpdateAgentConfig | Unset
        if isinstance(_agent_config, Unset):
            agent_config = UNSET
        else:
            agent_config = DaemonSettingsUpdateAgentConfig(_agent_config)

        daemon_settings_update = cls(
            backend=backend,
            resources=resources,
            mcp_gateway=mcp_gateway,
            agent_config=agent_config,
        )

        daemon_settings_update.additional_properties = d
        return daemon_settings_update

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
