from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Exec")


@_attrs_define
class Exec:
    """
    Attributes:
        id (str):
        sandbox_id (str):
        cmd (list[str]):
        tty (bool):
        running (bool):
        created_at (datetime.datetime):
        exit_code (int | None | Unset):
    """

    id: str
    sandbox_id: str
    cmd: list[str]
    tty: bool
    running: bool
    created_at: datetime.datetime
    exit_code: int | None | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        sandbox_id = self.sandbox_id

        cmd = self.cmd

        tty = self.tty

        running = self.running

        created_at = self.created_at.isoformat()

        exit_code: int | None | Unset
        if isinstance(self.exit_code, Unset):
            exit_code = UNSET
        else:
            exit_code = self.exit_code

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "sandbox_id": sandbox_id,
                "cmd": cmd,
                "tty": tty,
                "running": running,
                "created_at": created_at,
            }
        )
        if exit_code is not UNSET:
            field_dict["exit_code"] = exit_code

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        sandbox_id = d.pop("sandbox_id")

        cmd = cast(list[str], d.pop("cmd"))

        tty = d.pop("tty")

        running = d.pop("running")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        def _parse_exit_code(data: object) -> int | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(int | None | Unset, data)

        exit_code = _parse_exit_code(d.pop("exit_code", UNSET))

        exec_ = cls(
            id=id,
            sandbox_id=sandbox_id,
            cmd=cmd,
            tty=tty,
            running=running,
            created_at=created_at,
            exit_code=exit_code,
        )

        exec_.additional_properties = d
        return exec_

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
