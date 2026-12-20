from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.backend_info_kind import BackendInfoKind
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.backend_info_details import BackendInfoDetails


T = TypeVar("T", bound="BackendInfo")


@_attrs_define
class BackendInfo:
    """
    Attributes:
        name (str):
        available (bool):
        kind (BackendInfoKind | Unset): The type of isolation: `microvm` (a virtual machine with its own kernel),
            `gvisor` (a user-space kernel) or `plugin` (a driver plug-in, see `GET /v1/system/plugins`).
        reason (str | Unset):
        limited (list[str] | Unset):
        details (BackendInfoDetails | Unset):
    """

    name: str
    available: bool
    kind: BackendInfoKind | Unset = UNSET
    reason: str | Unset = UNSET
    limited: list[str] | Unset = UNSET
    details: BackendInfoDetails | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        available = self.available

        kind: str | Unset = UNSET
        if not isinstance(self.kind, Unset):
            kind = self.kind.value

        reason = self.reason

        limited: list[str] | Unset = UNSET
        if not isinstance(self.limited, Unset):
            limited = self.limited

        details: dict[str, Any] | Unset = UNSET
        if not isinstance(self.details, Unset):
            details = self.details.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "available": available,
            }
        )
        if kind is not UNSET:
            field_dict["kind"] = kind
        if reason is not UNSET:
            field_dict["reason"] = reason
        if limited is not UNSET:
            field_dict["limited"] = limited
        if details is not UNSET:
            field_dict["details"] = details

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.backend_info_details import BackendInfoDetails  # noqa: PLC0415

        d = dict(src_dict)
        name = d.pop("name")

        available = d.pop("available")

        _kind = d.pop("kind", UNSET)
        kind: BackendInfoKind | Unset
        if isinstance(_kind, Unset):
            kind = UNSET
        else:
            kind = BackendInfoKind(_kind)

        reason = d.pop("reason", UNSET)

        limited = cast(list[str], d.pop("limited", UNSET))

        _details = d.pop("details", UNSET)
        details: BackendInfoDetails | Unset
        if isinstance(_details, Unset):
            details = UNSET
        else:
            details = BackendInfoDetails.from_dict(_details)

        backend_info = cls(
            name=name,
            available=available,
            kind=kind,
            reason=reason,
            limited=limited,
            details=details,
        )

        backend_info.additional_properties = d
        return backend_info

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
