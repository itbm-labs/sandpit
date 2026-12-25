from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.setting import Setting


T = TypeVar("T", bound="SettingsList")


@_attrs_define
class SettingsList:
    """
    Attributes:
        file (str): The path of the settings file on the computer of the daemon.
        settings (list[Setting]):
        error (str | Unset): The error in the settings file. The daemon then uses the settings
            from before the error, and `settings` has them.
        restart_keys (list[str] | Unset): The keys with a new value that applies only after a restart of the daemon.
    """

    file: str
    settings: list[Setting]
    error: str | Unset = UNSET
    restart_keys: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        file = self.file

        settings = []
        for settings_item_data in self.settings:
            settings_item = settings_item_data.to_dict()
            settings.append(settings_item)

        error = self.error

        restart_keys: list[str] | Unset = UNSET
        if not isinstance(self.restart_keys, Unset):
            restart_keys = self.restart_keys

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "file": file,
                "settings": settings,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if restart_keys is not UNSET:
            field_dict["restart_keys"] = restart_keys

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.setting import Setting  # noqa: PLC0415

        d = dict(src_dict)
        file = d.pop("file")

        settings = []
        _settings = d.pop("settings")
        for settings_item_data in _settings:
            settings_item = Setting.from_dict(settings_item_data)

            settings.append(settings_item)

        error = d.pop("error", UNSET)

        restart_keys = cast(list[str], d.pop("restart_keys", UNSET))

        settings_list = cls(
            file=file,
            settings=settings,
            error=error,
            restart_keys=restart_keys,
        )

        settings_list.additional_properties = d
        return settings_list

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
