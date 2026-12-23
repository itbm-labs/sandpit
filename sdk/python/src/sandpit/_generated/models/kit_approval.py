from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_capability import KitCapability
    from ..models.kit_retained_volume import KitRetainedVolume
    from ..models.kit_widening import KitWidening


T = TypeVar("T", bound="KitApproval")


@_attrs_define
class KitApproval:
    """The kits of a `kit` approval. The display name and the widenings
    come partly from the kits, so they are untrusted. Show them only as
    escaped text.

        Attributes:
            identity (str): The kit identity.
            widenings (list[KitWidening]):
            display_name (str | Unset):
            refs (list[str] | Unset): The kit references of the sandbox.
            optional (list[KitCapability] | Unset): The optional capabilities that the answer can turn off with `reject`.
            retained_volumes (list[KitRetainedVolume] | Unset): The kept block volumes of the sandbox name that the sandbox
                gets again, with the data in them. A volume can hold data of
                an earlier sandbox with the same name.
    """

    identity: str
    widenings: list[KitWidening]
    display_name: str | Unset = UNSET
    refs: list[str] | Unset = UNSET
    optional: list[KitCapability] | Unset = UNSET
    retained_volumes: list[KitRetainedVolume] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        identity = self.identity

        widenings = []
        for widenings_item_data in self.widenings:
            widenings_item = widenings_item_data.to_dict()
            widenings.append(widenings_item)

        display_name = self.display_name

        refs: list[str] | Unset = UNSET
        if not isinstance(self.refs, Unset):
            refs = self.refs

        optional: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.optional, Unset):
            optional = []
            for optional_item_data in self.optional:
                optional_item = optional_item_data.to_dict()
                optional.append(optional_item)

        retained_volumes: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.retained_volumes, Unset):
            retained_volumes = []
            for retained_volumes_item_data in self.retained_volumes:
                retained_volumes_item = retained_volumes_item_data.to_dict()
                retained_volumes.append(retained_volumes_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "identity": identity,
                "widenings": widenings,
            }
        )
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if refs is not UNSET:
            field_dict["refs"] = refs
        if optional is not UNSET:
            field_dict["optional"] = optional
        if retained_volumes is not UNSET:
            field_dict["retained_volumes"] = retained_volumes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_capability import KitCapability  # noqa: PLC0415
        from ..models.kit_retained_volume import KitRetainedVolume  # noqa: PLC0415
        from ..models.kit_widening import KitWidening  # noqa: PLC0415

        d = dict(src_dict)
        identity = d.pop("identity")

        widenings = []
        _widenings = d.pop("widenings")
        for widenings_item_data in _widenings:
            widenings_item = KitWidening.from_dict(widenings_item_data)

            widenings.append(widenings_item)

        display_name = d.pop("display_name", UNSET)

        refs = cast(list[str], d.pop("refs", UNSET))

        _optional = d.pop("optional", UNSET)
        optional: list[KitCapability] | Unset = UNSET
        if _optional is not UNSET:
            optional = []
            for optional_item_data in _optional:
                optional_item = KitCapability.from_dict(optional_item_data)

                optional.append(optional_item)

        _retained_volumes = d.pop("retained_volumes", UNSET)
        retained_volumes: list[KitRetainedVolume] | Unset = UNSET
        if _retained_volumes is not UNSET:
            retained_volumes = []
            for retained_volumes_item_data in _retained_volumes:
                retained_volumes_item = KitRetainedVolume.from_dict(retained_volumes_item_data)

                retained_volumes.append(retained_volumes_item)

        kit_approval = cls(
            identity=identity,
            widenings=widenings,
            display_name=display_name,
            refs=refs,
            optional=optional,
            retained_volumes=retained_volumes,
        )

        kit_approval.additional_properties = d
        return kit_approval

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
