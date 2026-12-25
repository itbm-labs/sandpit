from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CloneDiff")


@_attrs_define
class CloneDiff:
    """The commits that the changes of a sandbox in clone mode compare. Set only in `clone` mode.

    Attributes:
        base (str): The newest commit of the clone that the host repository also has outside the remote of the sandbox.
            Empty when there is none.
        head (str): The commit of the `HEAD` of the clone. Empty when the clone has no commits.
        commits (int): The number of commits from `base` to `head`.
        uncommitted (bool): True when the changes have also the files that are not committed. False for a stopped
            sandbox.
        branch (str | Unset): The branch of the clone. Not set for a detached `HEAD`.
    """

    base: str
    head: str
    commits: int
    uncommitted: bool
    branch: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        base = self.base

        head = self.head

        commits = self.commits

        uncommitted = self.uncommitted

        branch = self.branch

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "base": base,
                "head": head,
                "commits": commits,
                "uncommitted": uncommitted,
            }
        )
        if branch is not UNSET:
            field_dict["branch"] = branch

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        base = d.pop("base")

        head = d.pop("head")

        commits = d.pop("commits")

        uncommitted = d.pop("uncommitted")

        branch = d.pop("branch", UNSET)

        clone_diff = cls(
            base=base,
            head=head,
            commits=commits,
            uncommitted=uncommitted,
            branch=branch,
        )

        clone_diff.additional_properties = d
        return clone_diff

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
