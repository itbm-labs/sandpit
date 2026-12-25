from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.volume_storage import VolumeStorage
from ..types import UNSET, Unset

T = TypeVar("T", bound="Volume")


@_attrs_define
class Volume:
    """
    Attributes:
        name (str):
        sandbox (str): The name of the sandbox of the volume. The sandbox can be removed.
        path (str): The guest path of the volume.
        storage (VolumeStorage): `block`: data on the host disk, which stays when the sandbox is removed. `tmpfs`: data
            in memory, which is empty after each stop.
        in_use (bool): True when a running sandbox uses the volume.
        owner (str | Unset): The identity of the kit that asked for the volume.
        size_bytes (int | Unset): The size that the kit asks for. Sandpit does not enforce it.
        used_bytes (int | Unset): The disk space that a block volume uses on the host.
        created_at (datetime.datetime | Unset):
    """

    name: str
    sandbox: str
    path: str
    storage: VolumeStorage
    in_use: bool
    owner: str | Unset = UNSET
    size_bytes: int | Unset = UNSET
    used_bytes: int | Unset = UNSET
    created_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        sandbox = self.sandbox

        path = self.path

        storage = self.storage.value

        in_use = self.in_use

        owner = self.owner

        size_bytes = self.size_bytes

        used_bytes = self.used_bytes

        created_at: str | Unset = UNSET
        if not isinstance(self.created_at, Unset):
            created_at = self.created_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "sandbox": sandbox,
                "path": path,
                "storage": storage,
                "in_use": in_use,
            }
        )
        if owner is not UNSET:
            field_dict["owner"] = owner
        if size_bytes is not UNSET:
            field_dict["size_bytes"] = size_bytes
        if used_bytes is not UNSET:
            field_dict["used_bytes"] = used_bytes
        if created_at is not UNSET:
            field_dict["created_at"] = created_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        sandbox = d.pop("sandbox")

        path = d.pop("path")

        storage = VolumeStorage(d.pop("storage"))

        in_use = d.pop("in_use")

        owner = d.pop("owner", UNSET)

        size_bytes = d.pop("size_bytes", UNSET)

        used_bytes = d.pop("used_bytes", UNSET)

        _created_at = d.pop("created_at", UNSET)
        created_at: datetime.datetime | Unset
        if isinstance(_created_at, Unset):
            created_at = UNSET
        else:
            created_at = datetime.datetime.fromisoformat(_created_at)

        volume = cls(
            name=name,
            sandbox=sandbox,
            path=path,
            storage=storage,
            in_use=in_use,
            owner=owner,
            size_bytes=size_bytes,
            used_bytes=used_bytes,
            created_at=created_at,
        )

        volume.additional_properties = d
        return volume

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
