from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.template_labels import TemplateLabels
    from ..models.template_share import TemplateShare


T = TypeVar("T", bound="Template")


@_attrs_define
class Template:
    """
    Attributes:
        id (str):
        ref (str): The newest name of the template, or its digest when it has no name.
        digest (str):
        size_bytes (int): The size of the unpacked root file system, also of the parts that
            other templates share. It is 0 when the template has only a base
            disk.
        pulled_at (datetime.datetime):
        in_use (bool):
        refs (list[str] | Unset): All names of the template, `ref` included.
        disk_bytes (int | Unset): All the disk space that the template uses: the downloaded layers,
            the unpacked root file system and the base disk. It includes
            `shared_bytes`. A removal of the template frees `disk_bytes`
            minus `shared_bytes`.
        shared_bytes (int | Unset): The part of `disk_bytes` that other templates or kits also use.
        shares (list[TemplateShare] | Unset): The parts of `shared_bytes`. Not set when the template shares
            nothing. For the disk space of several templates, add
            `disk_bytes` minus `shared_bytes` of each one, and add the share
            of each `id` one time.
        signed_by (list[str] | Unset): The fingerprints of the allowed keys that signed the image. Not
            set when no signature rule names the image.
        agent (str | Unset):
        agent_version (str | Unset): The version of the agent. Not set when the template does not tell it.
        workdir (str | Unset):
        labels (TemplateLabels | Unset):
        base_disk_bytes (int | Unset): The disk space of the disks that the microVM sandboxes of the
            template start from, also of the disk that other templates share.
            Not set when the template has no base disk.
    """

    id: str
    ref: str
    digest: str
    size_bytes: int
    pulled_at: datetime.datetime
    in_use: bool
    refs: list[str] | Unset = UNSET
    disk_bytes: int | Unset = UNSET
    shared_bytes: int | Unset = UNSET
    shares: list[TemplateShare] | Unset = UNSET
    signed_by: list[str] | Unset = UNSET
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

        refs: list[str] | Unset = UNSET
        if not isinstance(self.refs, Unset):
            refs = self.refs

        disk_bytes = self.disk_bytes

        shared_bytes = self.shared_bytes

        shares: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.shares, Unset):
            shares = []
            for shares_item_data in self.shares:
                shares_item = shares_item_data.to_dict()
                shares.append(shares_item)

        signed_by: list[str] | Unset = UNSET
        if not isinstance(self.signed_by, Unset):
            signed_by = self.signed_by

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
        if refs is not UNSET:
            field_dict["refs"] = refs
        if disk_bytes is not UNSET:
            field_dict["disk_bytes"] = disk_bytes
        if shared_bytes is not UNSET:
            field_dict["shared_bytes"] = shared_bytes
        if shares is not UNSET:
            field_dict["shares"] = shares
        if signed_by is not UNSET:
            field_dict["signed_by"] = signed_by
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
        from ..models.template_share import TemplateShare  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        ref = d.pop("ref")

        digest = d.pop("digest")

        size_bytes = d.pop("size_bytes")

        pulled_at = datetime.datetime.fromisoformat(d.pop("pulled_at"))

        in_use = d.pop("in_use")

        refs = cast(list[str], d.pop("refs", UNSET))

        disk_bytes = d.pop("disk_bytes", UNSET)

        shared_bytes = d.pop("shared_bytes", UNSET)

        _shares = d.pop("shares", UNSET)
        shares: list[TemplateShare] | Unset = UNSET
        if _shares is not UNSET:
            shares = []
            for shares_item_data in _shares:
                shares_item = TemplateShare.from_dict(shares_item_data)

                shares.append(shares_item)

        signed_by = cast(list[str], d.pop("signed_by", UNSET))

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
            refs=refs,
            disk_bytes=disk_bytes,
            shared_bytes=shared_bytes,
            shares=shares,
            signed_by=signed_by,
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
