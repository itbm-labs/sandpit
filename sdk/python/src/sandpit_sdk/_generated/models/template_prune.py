from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="TemplatePrune")


@_attrs_define
class TemplatePrune:
    """
    Attributes:
        all_ (bool | Unset): Remove each template that no sandbox uses, also when it has a reference. Default: False.
        dry_run (bool | Unset): Tell what the daemon would remove, and remove nothing. Default: False.
    """

    all_: bool | Unset = False
    dry_run: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def all(self) -> bool | Unset:
        """The JSON name of the field all_ (read-only)."""
        return self.all_

    def to_dict(self) -> dict[str, Any]:
        all_ = self.all_

        dry_run = self.dry_run

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if all_ is not UNSET:
            field_dict["all"] = all_
        if dry_run is not UNSET:
            field_dict["dry_run"] = dry_run

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        all_ = d.pop("all", UNSET)

        dry_run = d.pop("dry_run", UNSET)

        template_prune = cls(
            all_=all_,
            dry_run=dry_run,
        )

        template_prune.additional_properties = d
        return template_prune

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
