from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_state import SandboxState
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxUsage")


@_attrs_define
class SandboxUsage:
    """
    Attributes:
        id (str):
        name (str):
        bytes_ (int): The size of the disk of the sandbox.
        checkpoint_bytes (int | Unset): The size of the checkpoints of the sandbox. `bytes` does not
            include it, and `total_bytes` does. On a file system that shares
            the blocks of copies, the real use of the disk can be smaller.
        state (SandboxState | Unset): A sandbox stays `starting` until the lifecycle commands of its kits
            and the clone of its workspace end. In the state `error`, `error` of
            the sandbox says why, and `repair` says what the sandbox needs. A
            start of a sandbox in this state with no `repair` tries again.
        last_used_at (datetime.datetime | Unset):
        limit_bytes (int | Unset): The disk limit of the sandbox.
    """

    id: str
    name: str
    bytes_: int
    checkpoint_bytes: int | Unset = UNSET
    state: SandboxState | Unset = UNSET
    last_used_at: datetime.datetime | Unset = UNSET
    limit_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def bytes(self) -> int:
        """The JSON name of the field bytes_ (read-only)."""
        return self.bytes_

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        bytes_ = self.bytes_

        checkpoint_bytes = self.checkpoint_bytes

        state: str | Unset = UNSET
        if not isinstance(self.state, Unset):
            state = self.state.value

        last_used_at: str | Unset = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()

        limit_bytes = self.limit_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "bytes": bytes_,
            }
        )
        if checkpoint_bytes is not UNSET:
            field_dict["checkpoint_bytes"] = checkpoint_bytes
        if state is not UNSET:
            field_dict["state"] = state
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at
        if limit_bytes is not UNSET:
            field_dict["limit_bytes"] = limit_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        bytes_ = d.pop("bytes")

        checkpoint_bytes = d.pop("checkpoint_bytes", UNSET)

        _state = d.pop("state", UNSET)
        state: SandboxState | Unset
        if isinstance(_state, Unset):
            state = UNSET
        else:
            state = SandboxState(_state)

        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: datetime.datetime | Unset
        if isinstance(_last_used_at, Unset):
            last_used_at = UNSET
        else:
            last_used_at = datetime.datetime.fromisoformat(_last_used_at)

        limit_bytes = d.pop("limit_bytes", UNSET)

        sandbox_usage = cls(
            id=id,
            name=name,
            bytes_=bytes_,
            checkpoint_bytes=checkpoint_bytes,
            state=state,
            last_used_at=last_used_at,
            limit_bytes=limit_bytes,
        )

        sandbox_usage.additional_properties = d
        return sandbox_usage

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
