from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.checkpoint_reason import CheckpointReason
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.checkpoint_disk import CheckpointDisk
    from ..models.checkpoint_workspace import CheckpointWorkspace


T = TypeVar("T", bound="Checkpoint")


@_attrs_define
class Checkpoint:
    """A copy of the state of a sandbox. A part that the checkpoint does not have is not set.

    Attributes:
        id (str): The ID, for example `cp-1a2b3c4d`.
        sandbox_id (str):
        sandbox (str): The name of the sandbox.
        created_at (datetime.datetime):
        reason (CheckpointReason): `manual`: a client asked for the checkpoint. The daemon made the
            others itself: `run` before a run of the agent, `apply` before an
            apply in review mode, and `restore` before a restore. The daemon
            keeps only the newest ones of them (setting `checkpoints.keep`).
        name (str | Unset): The name that the client gave. It is unique in the sandbox.
        disk (CheckpointDisk | Unset): The copy of the disk of the sandbox.
        workspace (CheckpointWorkspace | Unset): The copy of the host workspace.
        warnings (list[str] | Unset): What the checkpoint does not have.
    """

    id: str
    sandbox_id: str
    sandbox: str
    created_at: datetime.datetime
    reason: CheckpointReason
    name: str | Unset = UNSET
    disk: CheckpointDisk | Unset = UNSET
    workspace: CheckpointWorkspace | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        sandbox_id = self.sandbox_id

        sandbox = self.sandbox

        created_at = self.created_at.isoformat()

        reason = self.reason.value

        name = self.name

        disk: dict[str, Any] | Unset = UNSET
        if not isinstance(self.disk, Unset):
            disk = self.disk.to_dict()

        workspace: dict[str, Any] | Unset = UNSET
        if not isinstance(self.workspace, Unset):
            workspace = self.workspace.to_dict()

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "sandbox_id": sandbox_id,
                "sandbox": sandbox,
                "created_at": created_at,
                "reason": reason,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if disk is not UNSET:
            field_dict["disk"] = disk
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.checkpoint_disk import CheckpointDisk  # noqa: PLC0415
        from ..models.checkpoint_workspace import CheckpointWorkspace  # noqa: PLC0415

        d = dict(src_dict)
        id = d.pop("id")

        sandbox_id = d.pop("sandbox_id")

        sandbox = d.pop("sandbox")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        reason = CheckpointReason(d.pop("reason"))

        name = d.pop("name", UNSET)

        _disk = d.pop("disk", UNSET)
        disk: CheckpointDisk | Unset
        if isinstance(_disk, Unset):
            disk = UNSET
        else:
            disk = CheckpointDisk.from_dict(_disk)

        _workspace = d.pop("workspace", UNSET)
        workspace: CheckpointWorkspace | Unset
        if isinstance(_workspace, Unset):
            workspace = UNSET
        else:
            workspace = CheckpointWorkspace.from_dict(_workspace)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        checkpoint = cls(
            id=id,
            sandbox_id=sandbox_id,
            sandbox=sandbox,
            created_at=created_at,
            reason=reason,
            name=name,
            disk=disk,
            workspace=workspace,
            warnings=warnings,
        )

        checkpoint.additional_properties = d
        return checkpoint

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
