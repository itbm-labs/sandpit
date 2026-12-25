from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.preset import Preset
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.approval_settings import ApprovalSettings


T = TypeVar("T", bound="Policy")


@_attrs_define
class Policy:
    """
    Attributes:
        default (Preset):
        preset_version (str):
        approvals (ApprovalSettings):
        file (str | Unset): Path of the policy file.
    """

    default: Preset
    preset_version: str
    approvals: ApprovalSettings
    file: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        default = self.default.value

        preset_version = self.preset_version

        approvals = self.approvals.to_dict()

        file = self.file

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "default": default,
                "preset_version": preset_version,
                "approvals": approvals,
            }
        )
        if file is not UNSET:
            field_dict["file"] = file

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.approval_settings import ApprovalSettings  # noqa: PLC0415

        d = dict(src_dict)
        default = Preset(d.pop("default"))

        preset_version = d.pop("preset_version")

        approvals = ApprovalSettings.from_dict(d.pop("approvals"))

        file = d.pop("file", UNSET)

        policy = cls(
            default=default,
            preset_version=preset_version,
            approvals=approvals,
            file=file,
        )

        policy.additional_properties = d
        return policy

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
