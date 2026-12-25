from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CheckpointDisk")


@_attrs_define
class CheckpointDisk:
    """The copy of the disk of the sandbox.

    Attributes:
        bytes_ (int): The size of the copy on the host disk.
        shared (bool | Unset): True when the file system of the host shares the blocks of the
            copy with the sandbox. Such a copy uses new disk space only for
            what changes later.
        paused_ms (int | Unset): The time in milliseconds for which the running sandbox could not write to its disk.
    """

    bytes_: int
    shared: bool | Unset = UNSET
    paused_ms: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def bytes(self) -> int:
        """The JSON name of the field bytes_ (read-only)."""
        return self.bytes_

    def to_dict(self) -> dict[str, Any]:
        bytes_ = self.bytes_

        shared = self.shared

        paused_ms = self.paused_ms

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "bytes": bytes_,
            }
        )
        if shared is not UNSET:
            field_dict["shared"] = shared
        if paused_ms is not UNSET:
            field_dict["paused_ms"] = paused_ms

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        bytes_ = d.pop("bytes")

        shared = d.pop("shared", UNSET)

        paused_ms = d.pop("paused_ms", UNSET)

        checkpoint_disk = cls(
            bytes_=bytes_,
            shared=shared,
            paused_ms=paused_ms,
        )

        checkpoint_disk.additional_properties = d
        return checkpoint_disk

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
