from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.bundle_agent_extension import BundleAgentExtension
    from ..models.bundle_kit_extension import BundleKitExtension


T = TypeVar("T", bound="BundleExtensions")


@_attrs_define
class BundleExtensions:
    """
    Attributes:
        kit (BundleKitExtension | Unset): The kits of a sandbox in a move bundle. The target daemon needs a grant for
            them.
        agent (BundleAgentExtension | Unset): The settings of the agent of a sandbox in a move bundle.
    """

    kit: BundleKitExtension | Unset = UNSET
    agent: BundleAgentExtension | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kit: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit, Unset):
            kit = self.kit.to_dict()

        agent: dict[str, Any] | Unset = UNSET
        if not isinstance(self.agent, Unset):
            agent = self.agent.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if kit is not UNSET:
            field_dict["kit"] = kit
        if agent is not UNSET:
            field_dict["agent"] = agent

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.bundle_agent_extension import BundleAgentExtension  # noqa: PLC0415
        from ..models.bundle_kit_extension import BundleKitExtension  # noqa: PLC0415

        d = dict(src_dict)
        _kit = d.pop("kit", UNSET)
        kit: BundleKitExtension | Unset
        if isinstance(_kit, Unset):
            kit = UNSET
        else:
            kit = BundleKitExtension.from_dict(_kit)

        _agent = d.pop("agent", UNSET)
        agent: BundleAgentExtension | Unset
        if isinstance(_agent, Unset):
            agent = UNSET
        else:
            agent = BundleAgentExtension.from_dict(_agent)

        bundle_extensions = cls(
            kit=kit,
            agent=agent,
        )

        bundle_extensions.additional_properties = d
        return bundle_extensions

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
