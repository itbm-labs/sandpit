from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="HostMount")


@_attrs_define
class HostMount:
    """A folder on the host that the daemon keeps for a kit (`host-mount@1`). A kit never names a host path.

    Attributes:
        id (str):
        identity (str): The identity of the kit that owns the folder.
        path (str): The guest path.
        host_path (str): The folder on the host.
        size_bytes (int | Unset):
        in_use (bool | Unset): True when a running sandbox uses the folder.
    """

    id: str
    identity: str
    path: str
    host_path: str
    size_bytes: int | Unset = UNSET
    in_use: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        identity = self.identity

        path = self.path

        host_path = self.host_path

        size_bytes = self.size_bytes

        in_use = self.in_use

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "identity": identity,
                "path": path,
                "host_path": host_path,
            }
        )
        if size_bytes is not UNSET:
            field_dict["size_bytes"] = size_bytes
        if in_use is not UNSET:
            field_dict["in_use"] = in_use

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        identity = d.pop("identity")

        path = d.pop("path")

        host_path = d.pop("host_path")

        size_bytes = d.pop("size_bytes", UNSET)

        in_use = d.pop("in_use", UNSET)

        host_mount = cls(
            id=id,
            identity=identity,
            path=path,
            host_path=host_path,
            size_bytes=size_bytes,
            in_use=in_use,
        )

        host_mount.additional_properties = d
        return host_mount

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
