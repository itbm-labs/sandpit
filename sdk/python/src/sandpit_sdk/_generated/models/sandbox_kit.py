from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.kit_phase import KitPhase
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_ref_args import KitRefArgs
    from ..models.kit_retained_volume import KitRetainedVolume
    from ..models.kit_selection import KitSelection
    from ..models.sandbox_kit_surface import SandboxKitSurface


T = TypeVar("T", bound="SandboxKit")


@_attrs_define
class SandboxKit:
    """
    Attributes:
        refs (list[KitRefArgs]):
        lock (str): The lock of the kit composition, as JSON text. A recreate keeps it when the kits did not change.
        selection (KitSelection | Unset): The selection record of the kit library. Its text comes from the
            kits, so it is untrusted. In each record, `members` are the paths of
            the requests in the kit descriptor, and `types` are the capability
            types of these requests.
        surface (SandboxKitSurface | Unset): The permission surface of the kits.
        phase (KitPhase | Unset): `install`: the install hooks of the kits run. `runtime`: the install is complete.
        retained_volumes (list[KitRetainedVolume] | Unset): The kept block volumes of an earlier sandbox with the same
            name that the sandbox got again, with their data.
    """

    refs: list[KitRefArgs]
    lock: str
    selection: KitSelection | Unset = UNSET
    surface: SandboxKitSurface | Unset = UNSET
    phase: KitPhase | Unset = UNSET
    retained_volumes: list[KitRetainedVolume] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        refs = []
        for refs_item_data in self.refs:
            refs_item = refs_item_data.to_dict()
            refs.append(refs_item)

        lock = self.lock

        selection: dict[str, Any] | Unset = UNSET
        if not isinstance(self.selection, Unset):
            selection = self.selection.to_dict()

        surface: dict[str, Any] | Unset = UNSET
        if not isinstance(self.surface, Unset):
            surface = self.surface.to_dict()

        phase: str | Unset = UNSET
        if not isinstance(self.phase, Unset):
            phase = self.phase.value

        retained_volumes: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.retained_volumes, Unset):
            retained_volumes = []
            for retained_volumes_item_data in self.retained_volumes:
                retained_volumes_item = retained_volumes_item_data.to_dict()
                retained_volumes.append(retained_volumes_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "refs": refs,
                "lock": lock,
            }
        )
        if selection is not UNSET:
            field_dict["selection"] = selection
        if surface is not UNSET:
            field_dict["surface"] = surface
        if phase is not UNSET:
            field_dict["phase"] = phase
        if retained_volumes is not UNSET:
            field_dict["retained_volumes"] = retained_volumes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415
        from ..models.kit_retained_volume import KitRetainedVolume  # noqa: PLC0415
        from ..models.kit_selection import KitSelection  # noqa: PLC0415
        from ..models.sandbox_kit_surface import SandboxKitSurface  # noqa: PLC0415

        d = dict(src_dict)
        refs = []
        _refs = d.pop("refs")
        for refs_item_data in _refs:
            refs_item = KitRefArgs.from_dict(refs_item_data)

            refs.append(refs_item)

        lock = d.pop("lock")

        _selection = d.pop("selection", UNSET)
        selection: KitSelection | Unset
        if isinstance(_selection, Unset):
            selection = UNSET
        else:
            selection = KitSelection.from_dict(_selection)

        _surface = d.pop("surface", UNSET)
        surface: SandboxKitSurface | Unset
        if isinstance(_surface, Unset):
            surface = UNSET
        else:
            surface = SandboxKitSurface.from_dict(_surface)

        _phase = d.pop("phase", UNSET)
        phase: KitPhase | Unset
        if isinstance(_phase, Unset):
            phase = UNSET
        else:
            phase = KitPhase(_phase)

        _retained_volumes = d.pop("retained_volumes", UNSET)
        retained_volumes: list[KitRetainedVolume] | Unset = UNSET
        if _retained_volumes is not UNSET:
            retained_volumes = []
            for retained_volumes_item_data in _retained_volumes:
                retained_volumes_item = KitRetainedVolume.from_dict(retained_volumes_item_data)

                retained_volumes.append(retained_volumes_item)

        sandbox_kit = cls(
            refs=refs,
            lock=lock,
            selection=selection,
            surface=surface,
            phase=phase,
            retained_volumes=retained_volumes,
        )

        sandbox_kit.additional_properties = d
        return sandbox_kit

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
