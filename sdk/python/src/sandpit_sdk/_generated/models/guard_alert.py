from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="GuardAlert")


@_attrs_define
class GuardAlert:
    """An alert of a workspace guard. The names of files come from the
    sandbox, so they are untrusted. No field has a value of the Git
    config.

        Attributes:
            id (str): The ID of the alert, for example `g-1a2b3c4d`.
            sandbox_id (str):
            sandbox (str): The name of the sandbox. The sandbox can be removed.
            kind (str): The kind of the alert, as in the `alert` event:
                `git-hook-restored`, `git-config` or `host-file`. A later version
                can have more.
            action (str): What Sandpit did: `removed` (it removed a new file or value),
                `restored` (it wrote the earlier file or value again), `moved` (it
                moved the file to `moved_to`), `found` (the change is still
                there), `failed` (it could not verify the file) or `replaced` (you
                restored an alert, and this is the file that was there).
            message (str): What happened.
            state (str): `open`, `accepted` or `restored`.
            restorable (bool): True when Sandpit has a copy that a restore can write.
            first_at (datetime.datetime):
            last_at (datetime.datetime):
            count (int): How often the same change came.
            path (str | Unset): The path of the file on the host.
            key (str | Unset): The key in the Git config.
            parts (list[str] | Unset): The parts of the file that changed, for example `scripts.postinstall`.
            writer (str | Unset): Who wrote the file: `sandbox` or `host`. Not set when Sandpit does
                not know it. A file of the agent has your user ID, as a file of
                your own programs.
            copy (str | Unset): The path of the copy on the host. Not set for a symbolic link and for a file that was not
                there.
            moved_to (str | Unset): The path where Sandpit moved the file because it could not make a copy.
            command (str | Unset): The command that undoes the action of Sandpit or that removes the change, for example
                `sandpit guard restore g-1a2b3c4d`.
    """

    id: str
    sandbox_id: str
    sandbox: str
    kind: str
    action: str
    message: str
    state: str
    restorable: bool
    first_at: datetime.datetime
    last_at: datetime.datetime
    count: int
    path: str | Unset = UNSET
    key: str | Unset = UNSET
    parts: list[str] | Unset = UNSET
    writer: str | Unset = UNSET
    copy: str | Unset = UNSET
    moved_to: str | Unset = UNSET
    command: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        sandbox_id = self.sandbox_id

        sandbox = self.sandbox

        kind = self.kind

        action = self.action

        message = self.message

        state = self.state

        restorable = self.restorable

        first_at = self.first_at.isoformat()

        last_at = self.last_at.isoformat()

        count = self.count

        path = self.path

        key = self.key

        parts: list[str] | Unset = UNSET
        if not isinstance(self.parts, Unset):
            parts = self.parts

        writer = self.writer

        copy = self.copy

        moved_to = self.moved_to

        command = self.command

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "sandbox_id": sandbox_id,
                "sandbox": sandbox,
                "kind": kind,
                "action": action,
                "message": message,
                "state": state,
                "restorable": restorable,
                "first_at": first_at,
                "last_at": last_at,
                "count": count,
            }
        )
        if path is not UNSET:
            field_dict["path"] = path
        if key is not UNSET:
            field_dict["key"] = key
        if parts is not UNSET:
            field_dict["parts"] = parts
        if writer is not UNSET:
            field_dict["writer"] = writer
        if copy is not UNSET:
            field_dict["copy"] = copy
        if moved_to is not UNSET:
            field_dict["moved_to"] = moved_to
        if command is not UNSET:
            field_dict["command"] = command

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        sandbox_id = d.pop("sandbox_id")

        sandbox = d.pop("sandbox")

        kind = d.pop("kind")

        action = d.pop("action")

        message = d.pop("message")

        state = d.pop("state")

        restorable = d.pop("restorable")

        first_at = datetime.datetime.fromisoformat(d.pop("first_at"))

        last_at = datetime.datetime.fromisoformat(d.pop("last_at"))

        count = d.pop("count")

        path = d.pop("path", UNSET)

        key = d.pop("key", UNSET)

        parts = cast(list[str], d.pop("parts", UNSET))

        writer = d.pop("writer", UNSET)

        copy = d.pop("copy", UNSET)

        moved_to = d.pop("moved_to", UNSET)

        command = d.pop("command", UNSET)

        guard_alert = cls(
            id=id,
            sandbox_id=sandbox_id,
            sandbox=sandbox,
            kind=kind,
            action=action,
            message=message,
            state=state,
            restorable=restorable,
            first_at=first_at,
            last_at=last_at,
            count=count,
            path=path,
            key=key,
            parts=parts,
            writer=writer,
            copy=copy,
            moved_to=moved_to,
            command=command,
        )

        guard_alert.additional_properties = d
        return guard_alert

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
