from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.kit_phase import KitPhase
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxKitSummary")


@_attrs_define
class SandboxKitSummary:
    """The kits of a sandbox. Set only for a sandbox with kits.

    Attributes:
        refs (list[str]): The kit references, the workload kit first.
        phase (KitPhase | Unset): `install`: the install hooks of the kits run. `runtime`: the install is complete.
    """

    refs: list[str]
    phase: KitPhase | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        refs = self.refs

        phase: str | Unset = UNSET
        if not isinstance(self.phase, Unset):
            phase = self.phase.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "refs": refs,
            }
        )
        if phase is not UNSET:
            field_dict["phase"] = phase

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        refs = cast(list[str], d.pop("refs"))

        _phase = d.pop("phase", UNSET)
        phase: KitPhase | Unset
        if isinstance(_phase, Unset):
            phase = UNSET
        else:
            phase = KitPhase(_phase)

        sandbox_kit_summary = cls(
            refs=refs,
            phase=phase,
        )

        sandbox_kit_summary.additional_properties = d
        return sandbox_kit_summary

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
