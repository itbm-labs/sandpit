from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxFork")


@_attrs_define
class SandboxFork:
    """
    Attributes:
        name (str | Unset): The name of the new sandbox. The default is `<name>-fork`, with a suffix when the name is
            taken.
        checkpoint (str | Unset): The ID or the name of a checkpoint of this sandbox, or `latest`. The default is the
            state of now.
        workspace (str | Unset): An absolute host path for a new workspace: a folder that does not
            exist, or an empty folder. The daemon copies the files of the
            workspace to it. Only for a sandbox in `direct` or `review` mode.
        worktree (str | Unset): Make a Git worktree with a new branch of this name on the host,
            copy the files of the workspace to it, and use it as the
            workspace. Only for a sandbox in `direct` or `review` mode.
        start (bool | Unset): Start the new sandbox. Default: False.
    """

    name: str | Unset = UNSET
    checkpoint: str | Unset = UNSET
    workspace: str | Unset = UNSET
    worktree: str | Unset = UNSET
    start: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        checkpoint = self.checkpoint

        workspace = self.workspace

        worktree = self.worktree

        start = self.start

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if name is not UNSET:
            field_dict["name"] = name
        if checkpoint is not UNSET:
            field_dict["checkpoint"] = checkpoint
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if worktree is not UNSET:
            field_dict["worktree"] = worktree
        if start is not UNSET:
            field_dict["start"] = start

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        checkpoint = d.pop("checkpoint", UNSET)

        workspace = d.pop("workspace", UNSET)

        worktree = d.pop("worktree", UNSET)

        start = d.pop("start", UNSET)

        sandbox_fork = cls(
            name=name,
            checkpoint=checkpoint,
            workspace=workspace,
            worktree=worktree,
            start=start,
        )

        sandbox_fork.additional_properties = d
        return sandbox_fork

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
