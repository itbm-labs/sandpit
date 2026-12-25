from __future__ import annotations

import builtins
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SSHKey")


@_attrs_define
class SSHKey:
    """A public key in the SSH agent of the host. No field holds private data.

    Attributes:
        fingerprint (str | Unset): The SHA-256 fingerprint, for example `SHA256:...`.
        type_ (str | Unset): The key type, for example `ssh-ed25519`.
        comment (str | Unset):
    """

    fingerprint: str | Unset = UNSET
    type_: str | Unset = UNSET
    comment: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> str | Unset:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    def to_dict(self) -> dict[str, Any]:
        fingerprint = self.fingerprint

        type_ = self.type_

        comment = self.comment

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if fingerprint is not UNSET:
            field_dict["fingerprint"] = fingerprint
        if type_ is not UNSET:
            field_dict["type"] = type_
        if comment is not UNSET:
            field_dict["comment"] = comment

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        fingerprint = d.pop("fingerprint", UNSET)

        type_ = d.pop("type", UNSET)

        comment = d.pop("comment", UNSET)

        ssh_key = cls(
            fingerprint=fingerprint,
            type_=type_,
            comment=comment,
        )

        ssh_key.additional_properties = d
        return ssh_key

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
