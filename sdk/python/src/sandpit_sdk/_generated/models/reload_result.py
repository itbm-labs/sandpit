from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.reload_part import ReloadPart


T = TypeVar("T", bound="ReloadResult")


@_attrs_define
class ReloadResult:
    """The result of a reload of the daemon.

    Attributes:
        ok (bool): True when no part has an error.
        parts (list[ReloadPart]):
        restart_keys (list[str]): The settings that differ from the settings of the start of the
            daemon, and that apply only after a restart of the daemon.
        warnings (list[str]): Problems that did not stop the reload.
    """

    ok: bool
    parts: list[ReloadPart]
    restart_keys: list[str]
    warnings: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        parts = []
        for parts_item_data in self.parts:
            parts_item = parts_item_data.to_dict()
            parts.append(parts_item)

        restart_keys = self.restart_keys

        warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ok": ok,
                "parts": parts,
                "restart_keys": restart_keys,
                "warnings": warnings,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.reload_part import ReloadPart  # noqa: PLC0415

        d = dict(src_dict)
        ok = d.pop("ok")

        parts = []
        _parts = d.pop("parts")
        for parts_item_data in _parts:
            parts_item = ReloadPart.from_dict(parts_item_data)

            parts.append(parts_item)

        restart_keys = cast(list[str], d.pop("restart_keys"))

        warnings = cast(list[str], d.pop("warnings"))

        reload_result = cls(
            ok=ok,
            parts=parts,
            restart_keys=restart_keys,
            warnings=warnings,
        )

        reload_result.additional_properties = d
        return reload_result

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
