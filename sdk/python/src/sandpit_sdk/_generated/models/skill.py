from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.skill_scope import SkillScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="Skill")


@_attrs_define
class Skill:
    """A skill of the store. `name`, `description` and `license` come from
    the author of the skill, so they are untrusted text.

        Attributes:
            name (str):
            source (str): The folder or the Git URL. A folder is a path on the computer that added the skill.
            digest (str): The digest of the names, the modes and the content of the files.
            scope (SkillScope):
            files (int):
            bytes_ (int):
            added_at (datetime.datetime):
            updated_at (datetime.datetime):
            description (str | Unset):
            license_ (str | Unset): The license of `SKILL.md`, or the name and the first line of the license file.
            commit (str | Unset): The full commit of a Git source.
            ref (str | Unset):
            path (str | Unset):
            workspace (str | Unset):
            agents (list[str] | Unset): The agents that get the skill. It is absent when all agents get it.
    """

    name: str
    source: str
    digest: str
    scope: SkillScope
    files: int
    bytes_: int
    added_at: datetime.datetime
    updated_at: datetime.datetime
    description: str | Unset = UNSET
    license_: str | Unset = UNSET
    commit: str | Unset = UNSET
    ref: str | Unset = UNSET
    path: str | Unset = UNSET
    workspace: str | Unset = UNSET
    agents: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def bytes(self) -> int:
        """The JSON name of the field bytes_ (read-only)."""
        return self.bytes_

    @property
    def license(self) -> str | Unset:
        """The JSON name of the field license_ (read-only)."""
        return self.license_

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        source = self.source

        digest = self.digest

        scope = self.scope.value

        files = self.files

        bytes_ = self.bytes_

        added_at = self.added_at.isoformat()

        updated_at = self.updated_at.isoformat()

        description = self.description

        license_ = self.license_

        commit = self.commit

        ref = self.ref

        path = self.path

        workspace = self.workspace

        agents: list[str] | Unset = UNSET
        if not isinstance(self.agents, Unset):
            agents = self.agents

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "source": source,
                "digest": digest,
                "scope": scope,
                "files": files,
                "bytes": bytes_,
                "added_at": added_at,
                "updated_at": updated_at,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if license_ is not UNSET:
            field_dict["license"] = license_
        if commit is not UNSET:
            field_dict["commit"] = commit
        if ref is not UNSET:
            field_dict["ref"] = ref
        if path is not UNSET:
            field_dict["path"] = path
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if agents is not UNSET:
            field_dict["agents"] = agents

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        source = d.pop("source")

        digest = d.pop("digest")

        scope = SkillScope(d.pop("scope"))

        files = d.pop("files")

        bytes_ = d.pop("bytes")

        added_at = datetime.datetime.fromisoformat(d.pop("added_at"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        description = d.pop("description", UNSET)

        license_ = d.pop("license", UNSET)

        commit = d.pop("commit", UNSET)

        ref = d.pop("ref", UNSET)

        path = d.pop("path", UNSET)

        workspace = d.pop("workspace", UNSET)

        agents = cast(list[str], d.pop("agents", UNSET))

        skill = cls(
            name=name,
            source=source,
            digest=digest,
            scope=scope,
            files=files,
            bytes_=bytes_,
            added_at=added_at,
            updated_at=updated_at,
            description=description,
            license_=license_,
            commit=commit,
            ref=ref,
            path=path,
            workspace=workspace,
            agents=agents,
        )

        skill.additional_properties = d
        return skill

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
