from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="MemoryKill")


@_attrs_define
class MemoryKill:
    """The processes in a running sandbox that the kernel of the host
    stopped because of the memory, since the sandbox started. The sandbox
    continues to run. Only the gVisor backend can tell it. Not set when
    there is no such process. When the kernel stops the sandbox itself,
    see `stop_reason`.

        Attributes:
            reason (str): Why the kernel stopped the processes. A later version can have
                more reasons.

                - `memory-limit`: the sandbox needed more than its memory limit.
                - `host-memory`: the host had no free memory.
            count (int): The number of processes.
            at (datetime.datetime): The time of the last one.
    """

    reason: str
    count: int
    at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        reason = self.reason

        count = self.count

        at = self.at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "reason": reason,
                "count": count,
                "at": at,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        reason = d.pop("reason")

        count = d.pop("count")

        at = datetime.datetime.fromisoformat(d.pop("at"))

        memory_kill = cls(
            reason=reason,
            count=count,
            at=at,
        )

        memory_kill.additional_properties = d
        return memory_kill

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
