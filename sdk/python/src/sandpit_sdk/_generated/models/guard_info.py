from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.guard_alert import GuardAlert


T = TypeVar("T", bound="GuardInfo")


@_attrs_define
class GuardInfo:
    """The open alerts of the workspace guards for this sandbox. Not set when there is none.

    Attributes:
        open_ (int): The number of the open alerts.
        alerts (list[GuardAlert]): The newest open alerts, at most 20, the newest first.
    """

    open_: int
    alerts: list[GuardAlert]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def open(self) -> int:
        """The JSON name of the field open_ (read-only)."""
        return self.open_

    def to_dict(self) -> dict[str, Any]:
        open_ = self.open_

        alerts = []
        for alerts_item_data in self.alerts:
            alerts_item = alerts_item_data.to_dict()
            alerts.append(alerts_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "open": open_,
                "alerts": alerts,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.guard_alert import GuardAlert  # noqa: PLC0415

        d = dict(src_dict)
        open_ = d.pop("open")

        alerts = []
        _alerts = d.pop("alerts")
        for alerts_item_data in _alerts:
            alerts_item = GuardAlert.from_dict(alerts_item_data)

            alerts.append(alerts_item)

        guard_info = cls(
            open_=open_,
            alerts=alerts,
        )

        guard_info.additional_properties = d
        return guard_info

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
