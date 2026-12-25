from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="WorktreeInfo")


@_attrs_define
class WorktreeInfo:
    """The Git worktree of a sandbox. Set only when `SandboxCreate.worktree` gave the workspace.

    Attributes:
        repository (str): The folder of the main work tree of the repository. The folder of the worktree is
            `Sandbox.workspace`.
        branch (str): The branch of the create. The agent can change to another branch.
        new_branch (bool): True when Sandpit made the branch.
    """

    repository: str
    branch: str
    new_branch: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        repository = self.repository

        branch = self.branch

        new_branch = self.new_branch

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "repository": repository,
                "branch": branch,
                "new_branch": new_branch,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        repository = d.pop("repository")

        branch = d.pop("branch")

        new_branch = d.pop("new_branch")

        worktree_info = cls(
            repository=repository,
            branch=branch,
            new_branch=new_branch,
        )

        worktree_info.additional_properties = d
        return worktree_info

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
