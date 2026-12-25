from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentAdd")


@_attrs_define
class AgentAdd:
    """
    Attributes:
        definition (str): The text of the agent file (YAML or JSON), at most 256 KiB.
        origin (str | Unset): Where the file comes from, for example its URL. A comment at the start of the stored file
            has it.
        replace (bool | Unset): Replace the agent file with the same name. Default: False.
    """

    definition: str
    origin: str | Unset = UNSET
    replace: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        definition = self.definition

        origin = self.origin

        replace = self.replace

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "definition": definition,
            }
        )
        if origin is not UNSET:
            field_dict["origin"] = origin
        if replace is not UNSET:
            field_dict["replace"] = replace

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        definition = d.pop("definition")

        origin = d.pop("origin", UNSET)

        replace = d.pop("replace", UNSET)

        agent_add = cls(
            definition=definition,
            origin=origin,
            replace=replace,
        )

        agent_add.additional_properties = d
        return agent_add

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
