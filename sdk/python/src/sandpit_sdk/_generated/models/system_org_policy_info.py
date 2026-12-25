from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.org_policy_state import OrgPolicyState
from ..types import UNSET, Unset

T = TypeVar("T", bound="SystemOrgPolicyInfo")


@_attrs_define
class SystemOrgPolicyInfo:
    """
    Attributes:
        state (OrgPolicyState): `none`: the host has no organisation policy. `active`: the bundle is
            valid. `invalid`: the bundle is not valid. `expired`: the bundle is
            past its end date. With `invalid` and `expired`, the daemon refuses
            new sandboxes and the network of the running sandboxes.
        name (str | Unset):
    """

    state: OrgPolicyState
    name: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        state = self.state.value

        name = self.name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "state": state,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        state = OrgPolicyState(d.pop("state"))

        name = d.pop("name", UNSET)

        system_org_policy_info = cls(
            state=state,
            name=name,
        )

        system_org_policy_info.additional_properties = d
        return system_org_policy_info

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
