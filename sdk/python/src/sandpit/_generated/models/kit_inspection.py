from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit import Kit
    from ..models.kit_capability import KitCapability
    from ..models.kit_inspection_surface import KitInspectionSurface
    from ..models.kit_widening import KitWidening


T = TypeVar("T", bound="KitInspection")


@_attrs_define
class KitInspection:
    """
    Attributes:
        kits (list[Kit]):
        capabilities (list[KitCapability]):
        surface (KitInspectionSurface): The composed permission surface of the kits, in the form of the Kit
            Specification.
        widenings (list[KitWidening]): The ways in which the surface is wider than the stored grant. Empty when the
            grant covers the surface.
        unsupported (list[str] | Unset): Capability types that a kit needs and that this daemon does not support. A
            create with these kits fails.
        warnings (list[str] | Unset):
    """

    kits: list[Kit]
    capabilities: list[KitCapability]
    surface: KitInspectionSurface
    widenings: list[KitWidening]
    unsupported: list[str] | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kits = []
        for kits_item_data in self.kits:
            kits_item = kits_item_data.to_dict()
            kits.append(kits_item)

        capabilities = []
        for capabilities_item_data in self.capabilities:
            capabilities_item = capabilities_item_data.to_dict()
            capabilities.append(capabilities_item)

        surface = self.surface.to_dict()

        widenings = []
        for widenings_item_data in self.widenings:
            widenings_item = widenings_item_data.to_dict()
            widenings.append(widenings_item)

        unsupported: list[str] | Unset = UNSET
        if not isinstance(self.unsupported, Unset):
            unsupported = self.unsupported

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kits": kits,
                "capabilities": capabilities,
                "surface": surface,
                "widenings": widenings,
            }
        )
        if unsupported is not UNSET:
            field_dict["unsupported"] = unsupported
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit import Kit  # noqa: PLC0415
        from ..models.kit_capability import KitCapability  # noqa: PLC0415
        from ..models.kit_inspection_surface import KitInspectionSurface  # noqa: PLC0415
        from ..models.kit_widening import KitWidening  # noqa: PLC0415

        d = dict(src_dict)
        kits = []
        _kits = d.pop("kits")
        for kits_item_data in _kits:
            kits_item = Kit.from_dict(kits_item_data)

            kits.append(kits_item)

        capabilities = []
        _capabilities = d.pop("capabilities")
        for capabilities_item_data in _capabilities:
            capabilities_item = KitCapability.from_dict(capabilities_item_data)

            capabilities.append(capabilities_item)

        surface = KitInspectionSurface.from_dict(d.pop("surface"))

        widenings = []
        _widenings = d.pop("widenings")
        for widenings_item_data in _widenings:
            widenings_item = KitWidening.from_dict(widenings_item_data)

            widenings.append(widenings_item)

        unsupported = cast(list[str], d.pop("unsupported", UNSET))

        warnings = cast(list[str], d.pop("warnings", UNSET))

        kit_inspection = cls(
            kits=kits,
            capabilities=capabilities,
            surface=surface,
            widenings=widenings,
            unsupported=unsupported,
            warnings=warnings,
        )

        kit_inspection.additional_properties = d
        return kit_inspection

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
