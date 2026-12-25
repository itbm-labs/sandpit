from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.template import Template


T = TypeVar("T", bound="TemplatePruneResult")


@_attrs_define
class TemplatePruneResult:
    """
    Attributes:
        templates (list[Template]):
        leftover_bytes (int): The part of `freed_bytes` that no template used, for example the files of a pull that
            stopped.
        freed_bytes (int): The disk space that the prune frees.
    """

    templates: list[Template]
    leftover_bytes: int
    freed_bytes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        templates = []
        for templates_item_data in self.templates:
            templates_item = templates_item_data.to_dict()
            templates.append(templates_item)

        leftover_bytes = self.leftover_bytes

        freed_bytes = self.freed_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "templates": templates,
                "leftover_bytes": leftover_bytes,
                "freed_bytes": freed_bytes,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.template import Template  # noqa: PLC0415

        d = dict(src_dict)
        templates = []
        _templates = d.pop("templates")
        for templates_item_data in _templates:
            templates_item = Template.from_dict(templates_item_data)

            templates.append(templates_item)

        leftover_bytes = d.pop("leftover_bytes")

        freed_bytes = d.pop("freed_bytes")

        template_prune_result = cls(
            templates=templates,
            leftover_bytes=leftover_bytes,
            freed_bytes=freed_bytes,
        )

        template_prune_result.additional_properties = d
        return template_prune_result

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
