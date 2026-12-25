from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.kit_options_skills_host_mode import KitOptionsSkillsHostMode
from ..types import UNSET, Unset

T = TypeVar("T", bound="KitOptions")


@_attrs_define
class KitOptions:
    """Host values for some kit capabilities. Each host path needs the
    scope `admin`: `ssh_agent_socket`, `ssh_known_hosts`,
    `git_identity_config`, `docker_auth_config` and
    `skills_host_store`.

        Attributes:
            ssh_agent_socket (str | Unset): The host SSH agent socket for `ssh-agent@1`. The default comes from
                `ssh_agent.socket`.
            ssh_known_hosts (str | Unset): A host `known_hosts` file for `ssh-agent@1`.
            git_identity_config (str | Unset): The host Git configuration file for `git-identity@1`, or `off`.
            docker_auth_config (str | Unset): The host Docker configuration file with registry credentials for `docker-
                auth@1`.
            skills_host_mode (KitOptionsSkillsHostMode | Unset): How the sandbox sees the host skill store for `agent-
                skills@1`: `readonly` or `off`.
            skills_host_store (str | Unset): The host folder of the skill store.
            open_url_isolated (bool | Unset): Keep the URLs of `open-url@1` in the sandbox, and do not open them on the
                host.
            open_url_budget (int | Unset): The largest number of URLs that `open-url@1` can open on the host. 0 means the
                default.
            clipboard_isolated (bool | Unset): Give `clipboard@1` a clipboard of the sandbox only, not the clipboard of the
                host. Default: True.
    """

    ssh_agent_socket: str | Unset = UNSET
    ssh_known_hosts: str | Unset = UNSET
    git_identity_config: str | Unset = UNSET
    docker_auth_config: str | Unset = UNSET
    skills_host_mode: KitOptionsSkillsHostMode | Unset = UNSET
    skills_host_store: str | Unset = UNSET
    open_url_isolated: bool | Unset = UNSET
    open_url_budget: int | Unset = UNSET
    clipboard_isolated: bool | Unset = True
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ssh_agent_socket = self.ssh_agent_socket

        ssh_known_hosts = self.ssh_known_hosts

        git_identity_config = self.git_identity_config

        docker_auth_config = self.docker_auth_config

        skills_host_mode: str | Unset = UNSET
        if not isinstance(self.skills_host_mode, Unset):
            skills_host_mode = self.skills_host_mode.value

        skills_host_store = self.skills_host_store

        open_url_isolated = self.open_url_isolated

        open_url_budget = self.open_url_budget

        clipboard_isolated = self.clipboard_isolated

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if ssh_agent_socket is not UNSET:
            field_dict["ssh_agent_socket"] = ssh_agent_socket
        if ssh_known_hosts is not UNSET:
            field_dict["ssh_known_hosts"] = ssh_known_hosts
        if git_identity_config is not UNSET:
            field_dict["git_identity_config"] = git_identity_config
        if docker_auth_config is not UNSET:
            field_dict["docker_auth_config"] = docker_auth_config
        if skills_host_mode is not UNSET:
            field_dict["skills_host_mode"] = skills_host_mode
        if skills_host_store is not UNSET:
            field_dict["skills_host_store"] = skills_host_store
        if open_url_isolated is not UNSET:
            field_dict["open_url_isolated"] = open_url_isolated
        if open_url_budget is not UNSET:
            field_dict["open_url_budget"] = open_url_budget
        if clipboard_isolated is not UNSET:
            field_dict["clipboard_isolated"] = clipboard_isolated

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ssh_agent_socket = d.pop("ssh_agent_socket", UNSET)

        ssh_known_hosts = d.pop("ssh_known_hosts", UNSET)

        git_identity_config = d.pop("git_identity_config", UNSET)

        docker_auth_config = d.pop("docker_auth_config", UNSET)

        _skills_host_mode = d.pop("skills_host_mode", UNSET)
        skills_host_mode: KitOptionsSkillsHostMode | Unset
        if isinstance(_skills_host_mode, Unset):
            skills_host_mode = UNSET
        else:
            skills_host_mode = KitOptionsSkillsHostMode(_skills_host_mode)

        skills_host_store = d.pop("skills_host_store", UNSET)

        open_url_isolated = d.pop("open_url_isolated", UNSET)

        open_url_budget = d.pop("open_url_budget", UNSET)

        clipboard_isolated = d.pop("clipboard_isolated", UNSET)

        kit_options = cls(
            ssh_agent_socket=ssh_agent_socket,
            ssh_known_hosts=ssh_known_hosts,
            git_identity_config=git_identity_config,
            docker_auth_config=docker_auth_config,
            skills_host_mode=skills_host_mode,
            skills_host_store=skills_host_store,
            open_url_isolated=open_url_isolated,
            open_url_budget=open_url_budget,
            clipboard_isolated=clipboard_isolated,
        )

        kit_options.additional_properties = d
        return kit_options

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
