from __future__ import annotations

import builtins
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.review_side_type import ReviewSideType
from ..types import UNSET, Unset

T = TypeVar("T", bound="ReviewSide")


@_attrs_define
class ReviewSide:
    """One side of a change: the host entry (`old`) or the sandbox entry
    (`new`). The `new` side comes from the guest, so it is untrusted.

        Attributes:
            type_ (ReviewSideType):
            mode (int | Unset): The permission bits, for example 420 (octal 0644).
            size (int | Unset): The size of a file in bytes.
            link (str | Unset): The target of a symbolic link.
            sha256 (str | Unset): The SHA-256 of the content of a file, as hex. Empty when the daemon did not read the file.
    """

    type_: ReviewSideType
    mode: int | Unset = UNSET
    size: int | Unset = UNSET
    link: str | Unset = UNSET
    sha256: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> ReviewSideType:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        mode = self.mode

        size = self.size

        link = self.link

        sha256 = self.sha256

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "type": type_,
            }
        )
        if mode is not UNSET:
            field_dict["mode"] = mode
        if size is not UNSET:
            field_dict["size"] = size
        if link is not UNSET:
            field_dict["link"] = link
        if sha256 is not UNSET:
            field_dict["sha256"] = sha256

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        type_ = ReviewSideType(d.pop("type"))

        mode = d.pop("mode", UNSET)

        size = d.pop("size", UNSET)

        link = d.pop("link", UNSET)

        sha256 = d.pop("sha256", UNSET)

        review_side = cls(
            type_=type_,
            mode=mode,
            size=size,
            link=link,
            sha256=sha256,
        )

        review_side.additional_properties = d
        return review_side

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
