from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.usage_group import UsageGroup
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.usage_item import UsageItem
    from ..models.usage_unread import UsageUnread


T = TypeVar("T", bound="UsageReport")


@_attrs_define
class UsageReport:
    """
    Attributes:
        by (UsageGroup): What one item of a usage report stands for. A day is a day in the time zone of the daemon.
        items (list[UsageItem]): The items with the most tokens first. Days are in the order of the time.
        total (UsageItem): The usage of one sandbox, agent, model or day. It has only the names of its group.
        unread (list[UsageUnread]):
        since (datetime.datetime | Unset):
        prices_date (str | Unset): The date of the price table of Sandpit, for example `2026-01-31`. It is missing when
            no cost comes from this table.
    """

    by: UsageGroup
    items: list[UsageItem]
    total: UsageItem
    unread: list[UsageUnread]
    since: datetime.datetime | Unset = UNSET
    prices_date: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        by = self.by.value

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)

        total = self.total.to_dict()

        unread = []
        for unread_item_data in self.unread:
            unread_item = unread_item_data.to_dict()
            unread.append(unread_item)

        since: str | Unset = UNSET
        if not isinstance(self.since, Unset):
            since = self.since.isoformat()

        prices_date = self.prices_date

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "by": by,
                "items": items,
                "total": total,
                "unread": unread,
            }
        )
        if since is not UNSET:
            field_dict["since"] = since
        if prices_date is not UNSET:
            field_dict["prices_date"] = prices_date

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.usage_item import UsageItem  # noqa: PLC0415
        from ..models.usage_unread import UsageUnread  # noqa: PLC0415

        d = dict(src_dict)
        by = UsageGroup(d.pop("by"))

        items = []
        _items = d.pop("items")
        for items_item_data in _items:
            items_item = UsageItem.from_dict(items_item_data)

            items.append(items_item)

        total = UsageItem.from_dict(d.pop("total"))

        unread = []
        _unread = d.pop("unread")
        for unread_item_data in _unread:
            unread_item = UsageUnread.from_dict(unread_item_data)

            unread.append(unread_item)

        _since = d.pop("since", UNSET)
        since: datetime.datetime | Unset
        if isinstance(_since, Unset):
            since = UNSET
        else:
            since = datetime.datetime.fromisoformat(_since)

        prices_date = d.pop("prices_date", UNSET)

        usage_report = cls(
            by=by,
            items=items,
            total=total,
            unread=unread,
            since=since,
            prices_date=prices_date,
        )

        usage_report.additional_properties = d
        return usage_report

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
