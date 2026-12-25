from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.notification_info_shown_by import NotificationInfoShownBy
from ..types import UNSET, Unset

T = TypeVar("T", bound="NotificationInfo")


@_attrs_define
class NotificationInfo:
    """How the daemon shows the notifications about the agents.

    Attributes:
        shown_by (NotificationInfoShownBy): The program that shows the next notification. `app`: the desktop
            app. `desktop`: the daemon, on the desktop of its host. `none`:
            no desktop shows it, so only an attached terminal can.
        events (list[str]): The events that cause a notification (`notifications.events` in the settings).
        reason (str | Unset): Why no desktop shows the notifications, and what to do.
    """

    shown_by: NotificationInfoShownBy
    events: list[str]
    reason: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        shown_by = self.shown_by.value

        events = self.events

        reason = self.reason

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "shown_by": shown_by,
                "events": events,
            }
        )
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        shown_by = NotificationInfoShownBy(d.pop("shown_by"))

        events = cast(list[str], d.pop("events"))

        reason = d.pop("reason", UNSET)

        notification_info = cls(
            shown_by=shown_by,
            events=events,
            reason=reason,
        )

        notification_info.additional_properties = d
        return notification_info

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
