from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.setting_value import SettingValue


T = TypeVar("T", bound="SettingsChange")


@_attrs_define
class SettingsChange:
    """
    Attributes:
        set_ (list[SettingValue] | Unset): The new values.
        unset (list[str] | Unset): Keys to remove from the file, so that their defaults apply. A
            name can also be a group of keys, for example `approvals`. A key
            that the file does not have is not an error.
    """

    set_: list[SettingValue] | Unset = UNSET
    unset: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def set(self) -> list[SettingValue] | Unset:
        """The JSON name of the field set_ (read-only)."""
        return self.set_

    def to_dict(self) -> dict[str, Any]:
        set_: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.set_, Unset):
            set_ = []
            for set_item_data in self.set_:
                set_item = set_item_data.to_dict()
                set_.append(set_item)

        unset: list[str] | Unset = UNSET
        if not isinstance(self.unset, Unset):
            unset = self.unset

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if set_ is not UNSET:
            field_dict["set"] = set_
        if unset is not UNSET:
            field_dict["unset"] = unset

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.setting_value import SettingValue  # noqa: PLC0415

        d = dict(src_dict)
        _set_ = d.pop("set", UNSET)
        set_: list[SettingValue] | Unset = UNSET
        if _set_ is not UNSET:
            set_ = []
            for set_item_data in _set_:
                set_item = SettingValue.from_dict(set_item_data)

                set_.append(set_item)

        unset = cast(list[str], d.pop("unset", UNSET))

        settings_change = cls(
            set_=set_,
            unset=unset,
        )

        settings_change.additional_properties = d
        return settings_change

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
