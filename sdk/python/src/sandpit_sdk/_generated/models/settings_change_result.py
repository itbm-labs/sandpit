from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.reload_result import ReloadResult
    from ..models.setting import Setting


T = TypeVar("T", bound="SettingsChangeResult")


@_attrs_define
class SettingsChangeResult:
    """
    Attributes:
        file (str): The path of the settings file on the computer of the daemon.
        settings (list[Setting]): The keys of the request with their new values.
        not_set (list[str]): The names of `unset` that the file did not have.
        reload (ReloadResult): The result of a reload of the daemon.
    """

    file: str
    settings: list[Setting]
    not_set: list[str]
    reload: ReloadResult
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        file = self.file

        settings = []
        for settings_item_data in self.settings:
            settings_item = settings_item_data.to_dict()
            settings.append(settings_item)

        not_set = self.not_set

        reload = self.reload.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "file": file,
                "settings": settings,
                "not_set": not_set,
                "reload": reload,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.reload_result import ReloadResult  # noqa: PLC0415
        from ..models.setting import Setting  # noqa: PLC0415

        d = dict(src_dict)
        file = d.pop("file")

        settings = []
        _settings = d.pop("settings")
        for settings_item_data in _settings:
            settings_item = Setting.from_dict(settings_item_data)

            settings.append(settings_item)

        not_set = cast(list[str], d.pop("not_set"))

        reload = ReloadResult.from_dict(d.pop("reload"))

        settings_change_result = cls(
            file=file,
            settings=settings,
            not_set=not_set,
            reload=reload,
        )

        settings_change_result.additional_properties = d
        return settings_change_result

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
