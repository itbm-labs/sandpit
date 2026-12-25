from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.checkpoint_part import CheckpointPart
from ..types import UNSET, Unset

T = TypeVar("T", bound="CheckpointCreate")


@_attrs_define
class CheckpointCreate:
    """
    Attributes:
        name (str | Unset): A name for the checkpoint: 2 to 63 letters, digits, hyphens and
            periods.
        parts (list[CheckpointPart] | Unset): The parts to copy. The default is each part that the sandbox has.
    """

    name: str | Unset = UNSET
    parts: list[CheckpointPart] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        parts: list[str] | Unset = UNSET
        if not isinstance(self.parts, Unset):
            parts = []
            for parts_item_data in self.parts:
                parts_item = parts_item_data.value
                parts.append(parts_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if name is not UNSET:
            field_dict["name"] = name
        if parts is not UNSET:
            field_dict["parts"] = parts

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _parts = d.pop("parts", UNSET)
        parts: list[CheckpointPart] | Unset = UNSET
        if _parts is not UNSET:
            parts = []
            for parts_item_data in _parts:
                parts_item = CheckpointPart(parts_item_data)

                parts.append(parts_item)

        checkpoint_create = cls(
            name=name,
            parts=parts,
        )

        checkpoint_create.additional_properties = d
        return checkpoint_create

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
