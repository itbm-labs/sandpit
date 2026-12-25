from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_selection_selected_item import KitSelectionSelectedItem
    from ..models.kit_selection_skipped_item import KitSelectionSkippedItem


T = TypeVar("T", bound="KitSelection")


@_attrs_define
class KitSelection:
    """The selection record of the kit library. Its text comes from the
    kits, so it is untrusted. In each record, `members` are the paths of
    the requests in the kit descriptor, and `types` are the capability
    types of these requests.

        Attributes:
            selected (list[KitSelectionSelectedItem] | Unset):
            skipped (list[KitSelectionSkippedItem] | Unset):
    """

    selected: list[KitSelectionSelectedItem] | Unset = UNSET
    skipped: list[KitSelectionSkippedItem] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        selected: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.selected, Unset):
            selected = []
            for selected_item_data in self.selected:
                selected_item = selected_item_data.to_dict()
                selected.append(selected_item)

        skipped: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.skipped, Unset):
            skipped = []
            for skipped_item_data in self.skipped:
                skipped_item = skipped_item_data.to_dict()
                skipped.append(skipped_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if selected is not UNSET:
            field_dict["selected"] = selected
        if skipped is not UNSET:
            field_dict["skipped"] = skipped

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_selection_selected_item import KitSelectionSelectedItem  # noqa: PLC0415
        from ..models.kit_selection_skipped_item import KitSelectionSkippedItem  # noqa: PLC0415

        d = dict(src_dict)
        _selected = d.pop("selected", UNSET)
        selected: list[KitSelectionSelectedItem] | Unset = UNSET
        if _selected is not UNSET:
            selected = []
            for selected_item_data in _selected:
                selected_item = KitSelectionSelectedItem.from_dict(selected_item_data)

                selected.append(selected_item)

        _skipped = d.pop("skipped", UNSET)
        skipped: list[KitSelectionSkippedItem] | Unset = UNSET
        if _skipped is not UNSET:
            skipped = []
            for skipped_item_data in _skipped:
                skipped_item = KitSelectionSkippedItem.from_dict(skipped_item_data)

                skipped.append(skipped_item)

        kit_selection = cls(
            selected=selected,
            skipped=skipped,
        )

        kit_selection.additional_properties = d
        return kit_selection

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
