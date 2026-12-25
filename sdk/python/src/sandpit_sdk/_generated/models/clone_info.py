from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CloneInfo")


@_attrs_define
class CloneInfo:
    """The clone of a sandbox in `clone` mode. Set only in `clone` mode.

    Attributes:
        source (str): The host repository. The guest gets it read-only at `/run/sandbox/source`.
        remote (str): The name of the remote in the host repository, `sandpit-<name>`.
        path (str): The path of the clone in the guest.
        ready (bool): True when the clone is complete. The daemon makes the clone at the first start.
    """

    source: str
    remote: str
    path: str
    ready: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        source = self.source

        remote = self.remote

        path = self.path

        ready = self.ready

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "source": source,
                "remote": remote,
                "path": path,
                "ready": ready,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        source = d.pop("source")

        remote = d.pop("remote")

        path = d.pop("path")

        ready = d.pop("ready")

        clone_info = cls(
            source=source,
            remote=remote,
            path=path,
            ready=ready,
        )

        clone_info.additional_properties = d
        return clone_info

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
