from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.review_apply_item_action import ReviewApplyItemAction
from ..models.review_apply_item_status import ReviewApplyItemStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="ReviewApplyItem")


@_attrs_define
class ReviewApplyItem:
    """
    Attributes:
        path (str):
        action (ReviewApplyItemAction):
        status (ReviewApplyItemStatus): `planned` is for a dry run. `skipped`: the daemon wrote nothing, because another
            change is in conflict.
        reason (str | Unset): Why the change is refused, in conflict or skipped.
    """

    path: str
    action: ReviewApplyItemAction
    status: ReviewApplyItemStatus
    reason: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        path = self.path

        action = self.action.value

        status = self.status.value

        reason = self.reason

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "path": path,
                "action": action,
                "status": status,
            }
        )
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        path = d.pop("path")

        action = ReviewApplyItemAction(d.pop("action"))

        status = ReviewApplyItemStatus(d.pop("status"))

        reason = d.pop("reason", UNSET)

        review_apply_item = cls(
            path=path,
            action=action,
            status=status,
            reason=reason,
        )

        review_apply_item.additional_properties = d
        return review_apply_item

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
