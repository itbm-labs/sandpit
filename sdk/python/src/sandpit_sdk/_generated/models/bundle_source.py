from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="BundleSource")


@_attrs_define
class BundleSource:
    """The daemon that made a move bundle.

    Attributes:
        daemon_id (str):
        version (str):
        os (str):
        arch (str):
        backend (str):
    """

    daemon_id: str
    version: str
    os: str
    arch: str
    backend: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        daemon_id = self.daemon_id

        version = self.version

        os = self.os

        arch = self.arch

        backend = self.backend

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "daemon_id": daemon_id,
                "version": version,
                "os": os,
                "arch": arch,
                "backend": backend,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        daemon_id = d.pop("daemon_id")

        version = d.pop("version")

        os = d.pop("os")

        arch = d.pop("arch")

        backend = d.pop("backend")

        bundle_source = cls(
            daemon_id=daemon_id,
            version=version,
            os=os,
            arch=arch,
            backend=backend,
        )

        bundle_source.additional_properties = d
        return bundle_source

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
