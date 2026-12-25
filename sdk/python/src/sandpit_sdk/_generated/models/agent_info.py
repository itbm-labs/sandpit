from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentInfo")


@_attrs_define
class AgentInfo:
    """An agent, and the version that a new sandbox gets.

    Attributes:
        name (str):
        description (str):
        custom_template (bool): True when the settings have a template reference for the agent
            (`agents.<name>.template`). A short name of a base template is not a reference.
        template_ready (bool): True when the template is on the host. If not, the next create
            makes it or pulls it.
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
        template (str | Unset): The reference of the template of a new sandbox. Not set when
            the daemon must ask the vendor first.
        template_id (str | Unset): The ID of the template. Set only when `template_ready` is true.
        template_bases (list[str] | Unset): The base templates (`slim`, `docker`, `full`) on which the host
            has the template with this version of the agent. A sandbox that
            selects one of them needs no download. When the registry has
            only `full`, a new sandbox uses the template on `full`, and
            `template_ready` stays false. Not set for a custom template.
    """

    name: str
    description: str
    custom_template: bool
    template_ready: bool
    version_setting: str | Unset = UNSET
    version: str | Unset = UNSET
    pinned_version: str | Unset = UNSET
    latest_version: str | Unset = UNSET
    checked_at: datetime.datetime | Unset = UNSET
    check_error: str | Unset = UNSET
    template: str | Unset = UNSET
    template_id: str | Unset = UNSET
    template_bases: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        description = self.description

        custom_template = self.custom_template

        template_ready = self.template_ready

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

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "description": description,
                "custom_template": custom_template,
                "template_ready": template_ready,
            }
        )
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

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        description = d.pop("description")

        custom_template = d.pop("custom_template")

        template_ready = d.pop("template_ready")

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

        agent_info = cls(
            name=name,
            description=description,
            custom_template=custom_template,
            template_ready=template_ready,
            version_setting=version_setting,
            version=version,
            pinned_version=pinned_version,
            latest_version=latest_version,
            checked_at=checked_at,
            check_error=check_error,
            template=template,
            template_id=template_id,
            template_bases=template_bases,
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
