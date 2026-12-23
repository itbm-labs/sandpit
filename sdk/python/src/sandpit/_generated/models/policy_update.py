from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.preset import Preset
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.approval_settings import ApprovalSettings


T = TypeVar("T", bound="PolicyUpdate")


@_attrs_define
class PolicyUpdate:
    """
    Attributes:
        default (Preset | Unset):
        approvals (ApprovalSettings | Unset):
    """

    default: Preset | Unset = UNSET
    approvals: ApprovalSettings | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        default: str | Unset = UNSET
        if not isinstance(self.default, Unset):
            default = self.default.value

        approvals: dict[str, Any] | Unset = UNSET
        if not isinstance(self.approvals, Unset):
            approvals = self.approvals.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if default is not UNSET:
            field_dict["default"] = default
        if approvals is not UNSET:
            field_dict["approvals"] = approvals

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.approval_settings import ApprovalSettings  # noqa: PLC0415

        d = dict(src_dict)
        _default = d.pop("default", UNSET)
        default: Preset | Unset
        if isinstance(_default, Unset):
            default = UNSET
        else:
            default = Preset(_default)

        _approvals = d.pop("approvals", UNSET)
        approvals: ApprovalSettings | Unset
        if isinstance(_approvals, Unset):
            approvals = UNSET
        else:
            approvals = ApprovalSettings.from_dict(_approvals)

        policy_update = cls(
            default=default,
            approvals=approvals,
        )

        policy_update.additional_properties = d
        return policy_update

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
