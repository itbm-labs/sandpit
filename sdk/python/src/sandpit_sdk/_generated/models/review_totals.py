from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ReviewTotals")


@_attrs_define
class ReviewTotals:
    """
    Attributes:
        files (int): The number of changes.
        added (int):
        modified (int):
        deleted (int):
        type_changed (int):
        conflicts (int):
        refused (int):
        lines_added (int):
        lines_deleted (int):
    """

    files: int
    added: int
    modified: int
    deleted: int
    type_changed: int
    conflicts: int
    refused: int
    lines_added: int
    lines_deleted: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        files = self.files

        added = self.added

        modified = self.modified

        deleted = self.deleted

        type_changed = self.type_changed

        conflicts = self.conflicts

        refused = self.refused

        lines_added = self.lines_added

        lines_deleted = self.lines_deleted

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "files": files,
                "added": added,
                "modified": modified,
                "deleted": deleted,
                "type_changed": type_changed,
                "conflicts": conflicts,
                "refused": refused,
                "lines_added": lines_added,
                "lines_deleted": lines_deleted,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        files = d.pop("files")

        added = d.pop("added")

        modified = d.pop("modified")

        deleted = d.pop("deleted")

        type_changed = d.pop("type_changed")

        conflicts = d.pop("conflicts")

        refused = d.pop("refused")

        lines_added = d.pop("lines_added")

        lines_deleted = d.pop("lines_deleted")

        review_totals = cls(
            files=files,
            added=added,
            modified=modified,
            deleted=deleted,
            type_changed=type_changed,
            conflicts=conflicts,
            refused=refused,
            lines_added=lines_added,
            lines_deleted=lines_deleted,
        )

        review_totals.additional_properties = d
        return review_totals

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
