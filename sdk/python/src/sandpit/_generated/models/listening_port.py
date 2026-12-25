from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ListeningPort")


@_attrs_define
class ListeningPort:
    """A TCP port that a program in a running sandbox listens on, and that a
    published port can reach.

        Attributes:
            guest_port (int): The TCP port in the guest.
            published (bool): True when the sandbox publishes the guest port.
            process (str | Unset): The name of the program, for example `node`. Not set when the
                guest agent cannot tell it. It has no control character.
            agent (bool | Unset): True when the coding agent itself listens on the port, for
                example for its login. The daemon never publishes such a port
                itself.
    """

    guest_port: int
    published: bool
    process: str | Unset = UNSET
    agent: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        guest_port = self.guest_port

        published = self.published

        process = self.process

        agent = self.agent

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "guest_port": guest_port,
                "published": published,
            }
        )
        if process is not UNSET:
            field_dict["process"] = process
        if agent is not UNSET:
            field_dict["agent"] = agent

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        guest_port = d.pop("guest_port")

        published = d.pop("published")

        process = d.pop("process", UNSET)

        agent = d.pop("agent", UNSET)

        listening_port = cls(
            guest_port=guest_port,
            published=published,
            process=process,
            agent=agent,
        )

        listening_port.additional_properties = d
        return listening_port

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
