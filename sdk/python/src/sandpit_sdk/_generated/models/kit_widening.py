from __future__ import annotations

import builtins
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="KitWidening")


@_attrs_define
class KitWidening:
    """One way in which kits ask for more than their grant, for example a
    new capability, a new host or a new mount. The text comes partly
    from the kit, so it is untrusted.

        Attributes:
            kind (str): The kind of widening, for example a new capability or a wider value.
            type_ (str): The capability type.
            detail (str | Unset): What is new.
            warning (str | Unset): A warning to show, for example for a wildcard host, `privileged@1` or a credential.
    """

    kind: str
    type_: str
    detail: str | Unset = UNSET
    warning: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> str:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    def to_dict(self) -> dict[str, Any]:
        kind = self.kind

        type_ = self.type_

        detail = self.detail

        warning = self.warning

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kind": kind,
                "type": type_,
            }
        )
        if detail is not UNSET:
            field_dict["detail"] = detail
        if warning is not UNSET:
            field_dict["warning"] = warning

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        kind = d.pop("kind")

        type_ = d.pop("type")

        detail = d.pop("detail", UNSET)

        warning = d.pop("warning", UNSET)

        kit_widening = cls(
            kind=kind,
            type_=type_,
            detail=detail,
            warning=warning,
        )

        kit_widening.additional_properties = d
        return kit_widening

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
