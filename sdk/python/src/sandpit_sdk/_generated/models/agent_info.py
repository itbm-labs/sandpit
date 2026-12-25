from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_info_source import AgentInfoSource
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_build import AgentBuild
    from ..models.agent_info_env import AgentInfoEnv
    from ..models.kit_ref_args import KitRefArgs


T = TypeVar("T", bound="AgentInfo")


@_attrs_define
class AgentInfo:
    """An agent that `createSandbox` accepts. The texts of an agent of the
    user come from its agent file, so they are untrusted. Show them only
    as escaped text.

        Attributes:
            name (str):
            description (str): One line that tells what the agent is. It can be empty.
            source (AgentInfoSource): `builtin`: an agent of this Sandpit version. `user`: the agent has an agent file of
                the user.
            custom_template (bool): True when the settings (`agents.<name>.template`) or the agent file give the template,
                and not Sandpit. A short name of a base template is not a template of your own.
            template_ready (bool): True when the template is on the host. If not, the next create
                makes it or pulls it.
            overrides (bool | Unset): True when the agent file changes the built-in agent with the same name.
            extends (str | Unset): The built-in agent that gives the values that the agent file does not set.
            file (str | Unset): The path of the agent file on the daemon host.
            error (str | Unset): Why the agent file is not valid, with the line and the column of
                the first errors. A create with the agent then fails, and the
                other fields have no values of the file.
            version_setting (str | Unset): The setting `agents.<name>.version`: `pinned`, `latest` or a
                version number. Not set for an agent with no version, and when
                `custom_template` is true.
            version (str | Unset): The version of the agent in a new sandbox. Not set when the
                daemon does not know it, for example with the setting `latest`
                before the first check.
            pinned_version (str | Unset): The version that the Sandpit project tested. Not set for an
                agent with no version.
            latest_version (str | Unset): The newest version that the vendor offered at the time
                `checked_at`. Not set before the first check.
            checked_at (datetime.datetime | Unset):
            check_error (str | Unset): The error of the check of this request.
            template (str | Unset): The reference of the template of a new sandbox. Not set for an
                agent that kits make, and when the daemon must ask the vendor for
                the version first.
            template_id (str | Unset): The ID of the template. Set only when `template_ready` is true.
            template_bases (list[str] | Unset): The base templates (`slim`, `docker`, `full`) on which the host
                has the template with this version of the agent. A sandbox that
                selects one of them needs no download. When the registry has
                only `full`, a new sandbox uses the template on `full`, and
                `template_ready` stays false. Not set for a custom template.
            command (list[str] | Unset): The start command, with the permission flags.
            prompt (list[str] | Unset): The command that runs the agent for one task, with no terminal.
                The item `{prompt}` stands for the task. Not set for an agent
                with no such command.
            resume (list[str] | Unset): The arguments after the start command that open the last
                conversation. Set only when the agent file gives them.
            permission_flags (list[str] | Unset): The flags that let the agent work with no question to the user. They are a
                part of `command` and of `prompt`.
            can_ask (bool | Unset): True when a sandbox can keep the permission prompts of the agent (`ask` of
                `createSandbox`).
            model_providers (list[str] | Unset): The model providers that a sandbox can give the agent (`model` of
                `createSandbox`). Not set when the agent cannot use another model
                server.
            services (list[str] | Unset): The credential services of the agent.
            hosts (list[str] | Unset): The host patterns that the network policy allows for the agent.
            env (AgentInfoEnv | Unset): The environment variables that the agent gives the sandbox.
            kits (list[KitRefArgs] | Unset): The kits of an agent that kits make, with the workload kit first.
            build (AgentBuild | Unset): How the daemon makes the template of an agent file at the first use.
            files (list[str] | Unset): The paths of the files that the agent file writes into the home folder of the agent.
            definition (str | Unset): The text of the agent file. Set only in the answers of `getAgent` and `addAgent`.
    """

    name: str
    description: str
    source: AgentInfoSource
    custom_template: bool
    template_ready: bool
    overrides: bool | Unset = UNSET
    extends: str | Unset = UNSET
    file: str | Unset = UNSET
    error: str | Unset = UNSET
    version_setting: str | Unset = UNSET
    version: str | Unset = UNSET
    pinned_version: str | Unset = UNSET
    latest_version: str | Unset = UNSET
    checked_at: datetime.datetime | Unset = UNSET
    check_error: str | Unset = UNSET
    template: str | Unset = UNSET
    template_id: str | Unset = UNSET
    template_bases: list[str] | Unset = UNSET
    command: list[str] | Unset = UNSET
    prompt: list[str] | Unset = UNSET
    resume: list[str] | Unset = UNSET
    permission_flags: list[str] | Unset = UNSET
    can_ask: bool | Unset = UNSET
    model_providers: list[str] | Unset = UNSET
    services: list[str] | Unset = UNSET
    hosts: list[str] | Unset = UNSET
    env: AgentInfoEnv | Unset = UNSET
    kits: list[KitRefArgs] | Unset = UNSET
    build: AgentBuild | Unset = UNSET
    files: list[str] | Unset = UNSET
    definition: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        description = self.description

        source = self.source.value

        custom_template = self.custom_template

        template_ready = self.template_ready

        overrides = self.overrides

        extends = self.extends

        file = self.file

        error = self.error

        version_setting = self.version_setting

        version = self.version

        pinned_version = self.pinned_version

        latest_version = self.latest_version

        checked_at: str | Unset = UNSET
        if not isinstance(self.checked_at, Unset):
            checked_at = self.checked_at.isoformat()

        check_error = self.check_error

        template = self.template

        template_id = self.template_id

        template_bases: list[str] | Unset = UNSET
        if not isinstance(self.template_bases, Unset):
            template_bases = self.template_bases

        command: list[str] | Unset = UNSET
        if not isinstance(self.command, Unset):
            command = self.command

        prompt: list[str] | Unset = UNSET
        if not isinstance(self.prompt, Unset):
            prompt = self.prompt

        resume: list[str] | Unset = UNSET
        if not isinstance(self.resume, Unset):
            resume = self.resume

        permission_flags: list[str] | Unset = UNSET
        if not isinstance(self.permission_flags, Unset):
            permission_flags = self.permission_flags

        can_ask = self.can_ask

        model_providers: list[str] | Unset = UNSET
        if not isinstance(self.model_providers, Unset):
            model_providers = self.model_providers

        services: list[str] | Unset = UNSET
        if not isinstance(self.services, Unset):
            services = self.services

        hosts: list[str] | Unset = UNSET
        if not isinstance(self.hosts, Unset):
            hosts = self.hosts

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        kits: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.kits, Unset):
            kits = []
            for kits_item_data in self.kits:
                kits_item = kits_item_data.to_dict()
                kits.append(kits_item)

        build: dict[str, Any] | Unset = UNSET
        if not isinstance(self.build, Unset):
            build = self.build.to_dict()

        files: list[str] | Unset = UNSET
        if not isinstance(self.files, Unset):
            files = self.files

        definition = self.definition

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "description": description,
                "source": source,
                "custom_template": custom_template,
                "template_ready": template_ready,
            }
        )
        if overrides is not UNSET:
            field_dict["overrides"] = overrides
        if extends is not UNSET:
            field_dict["extends"] = extends
        if file is not UNSET:
            field_dict["file"] = file
        if error is not UNSET:
            field_dict["error"] = error
        if version_setting is not UNSET:
            field_dict["version_setting"] = version_setting
        if version is not UNSET:
            field_dict["version"] = version
        if pinned_version is not UNSET:
            field_dict["pinned_version"] = pinned_version
        if latest_version is not UNSET:
            field_dict["latest_version"] = latest_version
        if checked_at is not UNSET:
            field_dict["checked_at"] = checked_at
        if check_error is not UNSET:
            field_dict["check_error"] = check_error
        if template is not UNSET:
            field_dict["template"] = template
        if template_id is not UNSET:
            field_dict["template_id"] = template_id
        if template_bases is not UNSET:
            field_dict["template_bases"] = template_bases
        if command is not UNSET:
            field_dict["command"] = command
        if prompt is not UNSET:
            field_dict["prompt"] = prompt
        if resume is not UNSET:
            field_dict["resume"] = resume
        if permission_flags is not UNSET:
            field_dict["permission_flags"] = permission_flags
        if can_ask is not UNSET:
            field_dict["can_ask"] = can_ask
        if model_providers is not UNSET:
            field_dict["model_providers"] = model_providers
        if services is not UNSET:
            field_dict["services"] = services
        if hosts is not UNSET:
            field_dict["hosts"] = hosts
        if env is not UNSET:
            field_dict["env"] = env
        if kits is not UNSET:
            field_dict["kits"] = kits
        if build is not UNSET:
            field_dict["build"] = build
        if files is not UNSET:
            field_dict["files"] = files
        if definition is not UNSET:
            field_dict["definition"] = definition

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_build import AgentBuild  # noqa: PLC0415
        from ..models.agent_info_env import AgentInfoEnv  # noqa: PLC0415
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415

        d = dict(src_dict)
        name = d.pop("name")

        description = d.pop("description")

        source = AgentInfoSource(d.pop("source"))

        custom_template = d.pop("custom_template")

        template_ready = d.pop("template_ready")

        overrides = d.pop("overrides", UNSET)

        extends = d.pop("extends", UNSET)

        file = d.pop("file", UNSET)

        error = d.pop("error", UNSET)

        version_setting = d.pop("version_setting", UNSET)

        version = d.pop("version", UNSET)

        pinned_version = d.pop("pinned_version", UNSET)

        latest_version = d.pop("latest_version", UNSET)

        _checked_at = d.pop("checked_at", UNSET)
        checked_at: datetime.datetime | Unset
        if isinstance(_checked_at, Unset):
            checked_at = UNSET
        else:
            checked_at = datetime.datetime.fromisoformat(_checked_at)

        check_error = d.pop("check_error", UNSET)

        template = d.pop("template", UNSET)

        template_id = d.pop("template_id", UNSET)

        template_bases = cast(list[str], d.pop("template_bases", UNSET))

        command = cast(list[str], d.pop("command", UNSET))

        prompt = cast(list[str], d.pop("prompt", UNSET))

        resume = cast(list[str], d.pop("resume", UNSET))

        permission_flags = cast(list[str], d.pop("permission_flags", UNSET))

        can_ask = d.pop("can_ask", UNSET)

        model_providers = cast(list[str], d.pop("model_providers", UNSET))

        services = cast(list[str], d.pop("services", UNSET))

        hosts = cast(list[str], d.pop("hosts", UNSET))

        _env = d.pop("env", UNSET)
        env: AgentInfoEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = AgentInfoEnv.from_dict(_env)

        _kits = d.pop("kits", UNSET)
        kits: list[KitRefArgs] | Unset = UNSET
        if _kits is not UNSET:
            kits = []
            for kits_item_data in _kits:
                kits_item = KitRefArgs.from_dict(kits_item_data)

                kits.append(kits_item)

        _build = d.pop("build", UNSET)
        build: AgentBuild | Unset
        if isinstance(_build, Unset):
            build = UNSET
        else:
            build = AgentBuild.from_dict(_build)

        files = cast(list[str], d.pop("files", UNSET))

        definition = d.pop("definition", UNSET)

        agent_info = cls(
            name=name,
            description=description,
            source=source,
            custom_template=custom_template,
            template_ready=template_ready,
            overrides=overrides,
            extends=extends,
            file=file,
            error=error,
            version_setting=version_setting,
            version=version,
            pinned_version=pinned_version,
            latest_version=latest_version,
            checked_at=checked_at,
            check_error=check_error,
            template=template,
            template_id=template_id,
            template_bases=template_bases,
            command=command,
            prompt=prompt,
            resume=resume,
            permission_flags=permission_flags,
            can_ask=can_ask,
            model_providers=model_providers,
            services=services,
            hosts=hosts,
            env=env,
            kits=kits,
            build=build,
            files=files,
            definition=definition,
        )

        agent_info.additional_properties = d
        return agent_info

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
