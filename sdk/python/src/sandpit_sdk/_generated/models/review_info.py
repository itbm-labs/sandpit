from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ReviewInfo")


@_attrs_define
class ReviewInfo:
    """The state of a sandbox in review mode. Set only in `review` mode.

    Attributes:
        pending (int): The number of changes that are not applied, at the last check. The changes are lost when you
            remove the sandbox. The changes in `.git` folders and of ignored paths do not count.
        files (int | Unset): The number of the changes in `pending` without the folders that
            only hold other changes. A new folder with nothing in it counts.
            An older daemon does not send it.
        checked_at (datetime.datetime | Unset): The time of the last check of the changes.
        applied_at (datetime.datetime | Unset): The time of the last apply or discard.
        unchecked (bool | Unset): True when the sandbox can have more changes than `pending` tells:
            it ran after the last check, or the daemon could not count the
            changes at the stop.
    """

    pending: int
    files: int | Unset = UNSET
    checked_at: datetime.datetime | Unset = UNSET
    applied_at: datetime.datetime | Unset = UNSET
    unchecked: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        pending = self.pending

        files = self.files

        checked_at: str | Unset = UNSET
        if not isinstance(self.checked_at, Unset):
            checked_at = self.checked_at.isoformat()

        applied_at: str | Unset = UNSET
        if not isinstance(self.applied_at, Unset):
            applied_at = self.applied_at.isoformat()

        unchecked = self.unchecked

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "pending": pending,
            }
        )
        if files is not UNSET:
            field_dict["files"] = files
        if checked_at is not UNSET:
            field_dict["checked_at"] = checked_at
        if applied_at is not UNSET:
            field_dict["applied_at"] = applied_at
        if unchecked is not UNSET:
            field_dict["unchecked"] = unchecked

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        pending = d.pop("pending")

        files = d.pop("files", UNSET)

        _checked_at = d.pop("checked_at", UNSET)
        checked_at: datetime.datetime | Unset
        if isinstance(_checked_at, Unset):
            checked_at = UNSET
        else:
            checked_at = datetime.datetime.fromisoformat(_checked_at)

        _applied_at = d.pop("applied_at", UNSET)
        applied_at: datetime.datetime | Unset
        if isinstance(_applied_at, Unset):
            applied_at = UNSET
        else:
            applied_at = datetime.datetime.fromisoformat(_applied_at)

        unchecked = d.pop("unchecked", UNSET)

        review_info = cls(
            pending=pending,
            files=files,
            checked_at=checked_at,
            applied_at=applied_at,
            unchecked=unchecked,
        )

        review_info.additional_properties = d
        return review_info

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
