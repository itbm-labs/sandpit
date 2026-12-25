from __future__ import annotations

import builtins
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_capability_decision import KitCapabilityDecision


T = TypeVar("T", bound="KitCapability")


@_attrs_define
class KitCapability:
    """One capability that a kit asks for. The name and the description come from the kit, so they are untrusted.

    Attributes:
        type_ (str): The capability type, for example `volume@1`.
        claimed (bool): True when this daemon supports the capability type.
        name (str | Unset):
        kit (str | Unset): The reference of the kit that asks for the capability.
        optional (bool | Unset): True when the kit works without the capability.
        group (str | Unset): The optional group of the capability.
        description (str | Unset):
        decision (KitCapabilityDecision | Unset): The decision of the daemon for one capability.
    """

    type_: str
    claimed: bool
    name: str | Unset = UNSET
    kit: str | Unset = UNSET
    optional: bool | Unset = UNSET
    group: str | Unset = UNSET
    description: str | Unset = UNSET
    decision: KitCapabilityDecision | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> str:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_

        claimed = self.claimed

        name = self.name

        kit = self.kit

        optional = self.optional

        group = self.group

        description = self.description

        decision: dict[str, Any] | Unset = UNSET
        if not isinstance(self.decision, Unset):
            decision = self.decision.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "type": type_,
                "claimed": claimed,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if kit is not UNSET:
            field_dict["kit"] = kit
        if optional is not UNSET:
            field_dict["optional"] = optional
        if group is not UNSET:
            field_dict["group"] = group
        if description is not UNSET:
            field_dict["description"] = description
        if decision is not UNSET:
            field_dict["decision"] = decision

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_capability_decision import KitCapabilityDecision  # noqa: PLC0415

        d = dict(src_dict)
        type_ = d.pop("type")

        claimed = d.pop("claimed")

        name = d.pop("name", UNSET)

        kit = d.pop("kit", UNSET)

        optional = d.pop("optional", UNSET)

        group = d.pop("group", UNSET)

        description = d.pop("description", UNSET)

        _decision = d.pop("decision", UNSET)
        decision: KitCapabilityDecision | Unset
        if isinstance(_decision, Unset):
            decision = UNSET
        else:
            decision = KitCapabilityDecision.from_dict(_decision)

        kit_capability = cls(
            type_=type_,
            claimed=claimed,
            name=name,
            kit=kit,
            optional=optional,
            group=group,
            description=description,
            decision=decision,
        )

        kit_capability.additional_properties = d
        return kit_capability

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
