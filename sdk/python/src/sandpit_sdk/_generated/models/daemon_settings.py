from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.daemon_settings_ports_auto_publish import DaemonSettingsPortsAutoPublish
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.daemon_settings_agents import DaemonSettingsAgents
    from ..models.resources import Resources


T = TypeVar("T", bound="DaemonSettings")


@_attrs_define
class DaemonSettings:
    """The settings of new sandboxes.

    Attributes:
        backend (str): The default backend: `auto`, `gvisor`, `libkrun`, `vz`, `openvmm` or `microvm`.
        resources (Resources):
        file (str): The path of the settings file.
        templates_base_image (str | Unset): The reference of the base image of templates (`templates.base_image`, or the
            default).
        agents (DaemonSettingsAgents | Unset): The template of each agent whose template the settings change
            (`agents.<name>.template`): agent name to template reference, or to the short name of a base template.
        mcp_gateway (bool | Unset): True when new sandboxes get the MCP gateway (`mcp.gateway`).
        ports_auto_publish (DaemonSettingsPortsAutoPublish | Unset): What happens with a port that a program in a
            sandbox listens on
            and that is not published (`ports.auto_publish`). With `off`, a
            client can show the port. With `ask`, a client asks the user if
            the daemon must publish the port. With `on`, the daemon publishes
            the port itself.
        agent_config (str | Unset): `share` when the sandboxes get the configuration files of the
            user for the agent (`agent_config`), else `off`. Not set when the
            settings file has no value, which means `off`.
    """

    backend: str
    resources: Resources
    file: str
    templates_base_image: str | Unset = UNSET
    agents: DaemonSettingsAgents | Unset = UNSET
    mcp_gateway: bool | Unset = UNSET
    ports_auto_publish: DaemonSettingsPortsAutoPublish | Unset = UNSET
    agent_config: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        backend = self.backend

        resources = self.resources.to_dict()

        file = self.file

        templates_base_image = self.templates_base_image

        agents: dict[str, Any] | Unset = UNSET
        if not isinstance(self.agents, Unset):
            agents = self.agents.to_dict()

        mcp_gateway = self.mcp_gateway

        ports_auto_publish: str | Unset = UNSET
        if not isinstance(self.ports_auto_publish, Unset):
            ports_auto_publish = self.ports_auto_publish.value

        agent_config = self.agent_config

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "backend": backend,
                "resources": resources,
                "file": file,
            }
        )
        if templates_base_image is not UNSET:
            field_dict["templates_base_image"] = templates_base_image
        if agents is not UNSET:
            field_dict["agents"] = agents
        if mcp_gateway is not UNSET:
            field_dict["mcp_gateway"] = mcp_gateway
        if ports_auto_publish is not UNSET:
            field_dict["ports_auto_publish"] = ports_auto_publish
        if agent_config is not UNSET:
            field_dict["agent_config"] = agent_config

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.daemon_settings_agents import DaemonSettingsAgents  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415

        d = dict(src_dict)
        backend = d.pop("backend")

        resources = Resources.from_dict(d.pop("resources"))

        file = d.pop("file")

        templates_base_image = d.pop("templates_base_image", UNSET)

        _agents = d.pop("agents", UNSET)
        agents: DaemonSettingsAgents | Unset
        if isinstance(_agents, Unset):
            agents = UNSET
        else:
            agents = DaemonSettingsAgents.from_dict(_agents)

        mcp_gateway = d.pop("mcp_gateway", UNSET)

        _ports_auto_publish = d.pop("ports_auto_publish", UNSET)
        ports_auto_publish: DaemonSettingsPortsAutoPublish | Unset
        if isinstance(_ports_auto_publish, Unset):
            ports_auto_publish = UNSET
        else:
            ports_auto_publish = DaemonSettingsPortsAutoPublish(_ports_auto_publish)

        agent_config = d.pop("agent_config", UNSET)

        daemon_settings = cls(
            backend=backend,
            resources=resources,
            file=file,
            templates_base_image=templates_base_image,
            agents=agents,
            mcp_gateway=mcp_gateway,
            ports_auto_publish=ports_auto_publish,
            agent_config=agent_config,
        )

        daemon_settings.additional_properties = d
        return daemon_settings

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
