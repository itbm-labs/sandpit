from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.template_labels import TemplateLabels


T = TypeVar("T", bound="Template")


@_attrs_define
class Template:
    """
    Attributes:
        id (str):
        ref (str):
        digest (str):
        size_bytes (int):
        pulled_at (datetime.datetime):
        in_use (bool):
        agent (str | Unset):
        agent_version (str | Unset): The version of the agent. Not set when the template does not tell it.
        workdir (str | Unset):
        labels (TemplateLabels | Unset):
        base_disk_bytes (int | Unset): The size of the base disk that the microVM sandboxes of the template share. Not
            set when the template has no base disk.
    """

    id: str
    ref: str
    digest: str
    size_bytes: int
    pulled_at: datetime.datetime
    in_use: bool
    agent: str | Unset = UNSET
    agent_version: str | Unset = UNSET
    workdir: str | Unset = UNSET
    labels: TemplateLabels | Unset = UNSET
    base_disk_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        ref = self.ref

        digest = self.digest

        size_bytes = self.size_bytes

        pulled_at = self.pulled_at.isoformat()

        in_use = self.in_use

        agent = self.agent

        agent_version = self.agent_version

        workdir = self.workdir

        labels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        base_disk_bytes = self.base_disk_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "ref": ref,
                "digest": digest,
                "size_bytes": size_bytes,
                "pulled_at": pulled_at,
                "in_use": in_use,
            }
        )
        if agent is not UNSET:
            field_dict["agent"] = agent
        if agent_version is not UNSET:
            field_dict["agent_version"] = agent_version
        if workdir is not UNSET:
            field_dict["workdir"] = workdir
        if labels is not UNSET:
            field_dict["labels"] = labels
        if base_disk_bytes is not UNSET:
            field_dict["base_disk_bytes"] = base_disk_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.template_labels import TemplateLabels  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        ref = d.pop("ref")

        digest = d.pop("digest")

        size_bytes = d.pop("size_bytes")

        pulled_at = datetime.datetime.fromisoformat(d.pop("pulled_at"))

        in_use = d.pop("in_use")

        agent = d.pop("agent", UNSET)

        agent_version = d.pop("agent_version", UNSET)

        workdir = d.pop("workdir", UNSET)

        _labels = d.pop("labels", UNSET)
        labels: TemplateLabels | Unset
        if isinstance(_labels, Unset):
            labels = UNSET
        else:
            labels = TemplateLabels.from_dict(_labels)

        base_disk_bytes = d.pop("base_disk_bytes", UNSET)

        template = cls(
            id=id,
            ref=ref,
            digest=digest,
            size_bytes=size_bytes,
            pulled_at=pulled_at,
            in_use=in_use,
            agent=agent,
            agent_version=agent_version,
            workdir=workdir,
            labels=labels,
            base_disk_bytes=base_disk_bytes,
        )

        template.additional_properties = d
        return template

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
