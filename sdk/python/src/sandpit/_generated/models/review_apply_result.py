from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.review_apply_item import ReviewApplyItem


T = TypeVar("T", bound="ReviewApplyResult")


@_attrs_define
class ReviewApplyResult:
    """
    Attributes:
        items (list[ReviewApplyItem]):
        dry_run (bool):
        applied (int):
        refused (int):
        conflicts (int):
    """

    items: list[ReviewApplyItem]
    dry_run: bool
    applied: int
    refused: int
    conflicts: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)

        dry_run = self.dry_run

        applied = self.applied

        refused = self.refused

        conflicts = self.conflicts

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "items": items,
                "dry_run": dry_run,
                "applied": applied,
                "refused": refused,
                "conflicts": conflicts,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.review_apply_item import ReviewApplyItem  # noqa: PLC0415

        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in _items:
            items_item = ReviewApplyItem.from_dict(items_item_data)

            items.append(items_item)

        dry_run = d.pop("dry_run")

        applied = d.pop("applied")

        refused = d.pop("refused")

        conflicts = d.pop("conflicts")

        review_apply_result = cls(
            items=items,
            dry_run=dry_run,
            applied=applied,
            refused=refused,
            conflicts=conflicts,
        )

        review_apply_result.additional_properties = d
        return review_apply_result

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
