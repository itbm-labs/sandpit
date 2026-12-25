from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxUsage")


@_attrs_define
class SandboxUsage:
    """
    Attributes:
        id (str):
        name (str):
        bytes_ (int): The size of the disk of the sandbox.
        checkpoint_bytes (int | Unset): The size of the checkpoints of the sandbox. `bytes` does not
            include it, and `total_bytes` does. On a file system that shares
            the blocks of copies, the real use of the disk can be smaller.
    """

    id: str
    name: str
    bytes_: int
    checkpoint_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        bytes_ = self.bytes_

        checkpoint_bytes = self.checkpoint_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "bytes": bytes_,
            }
        )
        if checkpoint_bytes is not UNSET:
            field_dict["checkpoint_bytes"] = checkpoint_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        bytes_ = d.pop("bytes")

        checkpoint_bytes = d.pop("checkpoint_bytes", UNSET)

        sandbox_usage = cls(
            id=id,
            name=name,
            bytes_=bytes_,
            checkpoint_bytes=checkpoint_bytes,
        )

        sandbox_usage.additional_properties = d
        return sandbox_usage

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
