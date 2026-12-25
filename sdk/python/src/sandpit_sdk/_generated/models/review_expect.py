from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ReviewExpect")


@_attrs_define
class ReviewExpect:
    """The digests of a change that the client saw. When they are not the digests of the change now, the change is a
    conflict.

        Attributes:
            path (str):
            old_digest (str | Unset):
            new_digest (str | Unset):
    """

    path: str
    old_digest: str | Unset = UNSET
    new_digest: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        path = self.path

        old_digest = self.old_digest

        new_digest = self.new_digest

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "path": path,
            }
        )
        if old_digest is not UNSET:
            field_dict["old_digest"] = old_digest
        if new_digest is not UNSET:
            field_dict["new_digest"] = new_digest

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        path = d.pop("path")

        old_digest = d.pop("old_digest", UNSET)

        new_digest = d.pop("new_digest", UNSET)

        review_expect = cls(
            path=path,
            old_digest=old_digest,
            new_digest=new_digest,
        )

        review_expect.additional_properties = d
        return review_expect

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
