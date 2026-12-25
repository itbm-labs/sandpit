from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="TemplateRef")


@_attrs_define
class TemplateRef:
    """
    Attributes:
        ref (str):
        digest (str | Unset):
        base (str | Unset): The base template that the template starts from: `slim`,
            `docker` or `full`. Each one has all that the ones before it
            have. Not set when the template does not tell it.
    """

    ref: str
    digest: str | Unset = UNSET
    base: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ref = self.ref

        digest = self.digest

        base = self.base

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ref": ref,
            }
        )
        if digest is not UNSET:
            field_dict["digest"] = digest
        if base is not UNSET:
            field_dict["base"] = base

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ref = d.pop("ref")

        digest = d.pop("digest", UNSET)

        base = d.pop("base", UNSET)

        template_ref = cls(
            ref=ref,
            digest=digest,
            base=base,
        )

        template_ref.additional_properties = d
        return template_ref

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
