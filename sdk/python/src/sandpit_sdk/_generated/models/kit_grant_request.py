from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_ref_args import KitRefArgs


T = TypeVar("T", bound="KitGrantRequest")


@_attrs_define
class KitGrantRequest:
    """
    Attributes:
        kits (list[KitRefArgs]): The workload kit first, then the mixin kits.
        agent (str | Unset): The built-in agent that takes the place of the workload kit when
            no kit is one, for example `claude`. The default is `shell`.
        reject_capabilities (list[str] | Unset): Optional capability types to turn off.
        accept (list[str] | Unset): The capability types that the user saw and accepted. When this
            list is set and the composed surface needs a type that is not
            in it, the daemon stores no grant and the answer is `conflict`.
    """

    kits: list[KitRefArgs]
    agent: str | Unset = UNSET
    reject_capabilities: list[str] | Unset = UNSET
    accept: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kits = []
        for kits_item_data in self.kits:
            kits_item = kits_item_data.to_dict()
            kits.append(kits_item)

        agent = self.agent

        reject_capabilities: list[str] | Unset = UNSET
        if not isinstance(self.reject_capabilities, Unset):
            reject_capabilities = self.reject_capabilities

        accept: list[str] | Unset = UNSET
        if not isinstance(self.accept, Unset):
            accept = self.accept

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kits": kits,
            }
        )
        if agent is not UNSET:
            field_dict["agent"] = agent
        if reject_capabilities is not UNSET:
            field_dict["reject_capabilities"] = reject_capabilities
        if accept is not UNSET:
            field_dict["accept"] = accept

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415

        d = dict(src_dict)
        kits = []
        _kits = d.pop("kits")
        for kits_item_data in _kits:
            kits_item = KitRefArgs.from_dict(kits_item_data)

            kits.append(kits_item)

        agent = d.pop("agent", UNSET)

        reject_capabilities = cast(list[str], d.pop("reject_capabilities", UNSET))

        accept = cast(list[str], d.pop("accept", UNSET))

        kit_grant_request = cls(
            kits=kits,
            agent=agent,
            reject_capabilities=reject_capabilities,
            accept=accept,
        )

        kit_grant_request.additional_properties = d
        return kit_grant_request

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
