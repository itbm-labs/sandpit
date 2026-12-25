from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="NetworkLogInfo")


@_attrs_define
class NetworkLogInfo:
    """The state of the network log. Its file is `paths.audit_log`.

    Attributes:
        lost (int): The number of records that the daemon could not write to the file since it started.
        failing (bool): True when the daemon could not write the last record.
        error (str | Unset): The last write error. Not set when no record is lost.
        last_lost_at (datetime.datetime | Unset): The time of the last lost record.
    """

    lost: int
    failing: bool
    error: str | Unset = UNSET
    last_lost_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        lost = self.lost

        failing = self.failing

        error = self.error

        last_lost_at: str | Unset = UNSET
        if not isinstance(self.last_lost_at, Unset):
            last_lost_at = self.last_lost_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "lost": lost,
                "failing": failing,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if last_lost_at is not UNSET:
            field_dict["last_lost_at"] = last_lost_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        lost = d.pop("lost")

        failing = d.pop("failing")

        error = d.pop("error", UNSET)

        _last_lost_at = d.pop("last_lost_at", UNSET)
        last_lost_at: datetime.datetime | Unset
        if isinstance(_last_lost_at, Unset):
            last_lost_at = UNSET
        else:
            last_lost_at = datetime.datetime.fromisoformat(_last_lost_at)

        network_log_info = cls(
            lost=lost,
            failing=failing,
            error=error,
            last_lost_at=last_lost_at,
        )

        network_log_info.additional_properties = d
        return network_log_info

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
