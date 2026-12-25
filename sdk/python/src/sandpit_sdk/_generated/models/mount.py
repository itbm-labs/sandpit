from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Mount")


@_attrs_define
class Mount:
    """
    Attributes:
        source (str): Absolute host path.
        destination (str): Absolute guest path. In a create request, a path that starts
            with `~/` is in the home folder of the sandbox user.
        read_only (bool | Unset):  Default: False.
        review (bool | Unset): True when the mount is the read-only lower layer of the review overlay.
    """

    source: str
    destination: str
    read_only: bool | Unset = False
    review: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        source = self.source

        destination = self.destination

        read_only = self.read_only

        review = self.review

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "source": source,
                "destination": destination,
            }
        )
        if read_only is not UNSET:
            field_dict["read_only"] = read_only
        if review is not UNSET:
            field_dict["review"] = review

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        source = d.pop("source")

        destination = d.pop("destination")

        read_only = d.pop("read_only", UNSET)

        review = d.pop("review", UNSET)

        mount = cls(
            source=source,
            destination=destination,
            read_only=read_only,
            review=review,
        )

        mount.additional_properties = d
        return mount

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
