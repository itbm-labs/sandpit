from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="TemplatePull")


@_attrs_define
class TemplatePull:
    """
    Attributes:
        ref (str): An image reference, `oci-layout:/path[:tag]`,
            `docker-archive:/path.tar`, or `slim`, `docker` or `full`. With
            `agent`, the base image of the template: `slim`, `docker`,
            `full` or the base image of the settings. An empty text selects
            the base image of a new sandbox.
        agent (str | Unset): The name of an agent, for example `claude`. The daemon then
            makes the official template of the agent. A daemon with no
            function `official-templates` refuses this field.
    """

    ref: str
    agent: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ref = self.ref

        agent = self.agent

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ref": ref,
            }
        )
        if agent is not UNSET:
            field_dict["agent"] = agent

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ref = d.pop("ref")

        agent = d.pop("agent", UNSET)

        template_pull = cls(
            ref=ref,
            agent=agent,
        )

        template_pull.additional_properties = d
        return template_pull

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
