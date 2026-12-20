from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_grant_surface import KitGrantSurface


T = TypeVar("T", bound="KitGrant")


@_attrs_define
class KitGrant:
    """The permission surface that the user accepted for a kit identity.

    Attributes:
        id (str):
        identity (str): The kit identity, from the repository and the digest of each kit of the composition.
        surface (KitGrantSurface): The accepted permission surface.
        approved_at (datetime.datetime):
        rejected (list[str] | Unset): The optional capability types that the user turned off.
    """

    id: str
    identity: str
    surface: KitGrantSurface
    approved_at: datetime.datetime
    rejected: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        identity = self.identity

        surface = self.surface.to_dict()

        approved_at = self.approved_at.isoformat()

        rejected: list[str] | Unset = UNSET
        if not isinstance(self.rejected, Unset):
            rejected = self.rejected

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "identity": identity,
                "surface": surface,
                "approved_at": approved_at,
            }
        )
        if rejected is not UNSET:
            field_dict["rejected"] = rejected

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_grant_surface import KitGrantSurface  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        identity = d.pop("identity")

        surface = KitGrantSurface.from_dict(d.pop("surface"))

        approved_at = datetime.datetime.fromisoformat(d.pop("approved_at"))

        rejected = cast(list[str], d.pop("rejected", UNSET))

        kit_grant = cls(
            id=id,
            identity=identity,
            surface=surface,
            approved_at=approved_at,
            rejected=rejected,
        )

        kit_grant.additional_properties = d
        return kit_grant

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
