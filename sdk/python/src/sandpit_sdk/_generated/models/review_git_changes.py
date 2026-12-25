from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ReviewGitChanges")


@_attrs_define
class ReviewGitChanges:
    """The changes in the `.git` folders of the sandbox that are not in the
    list. They are private to the sandbox, because the daemon never
    applies them. The counts come from the guest, so they are untrusted.

        Attributes:
            changes (int): The number of changes in `.git` folders.
            commits (int): The number of commits of the branches and of `HEAD` of the sandbox that the host does not have.
            commits_unknown (bool): True when the sandbox can have more commits than `commits`, for example in a pack file.
            stash (bool): True when the sandbox has a new Git stash.
    """

    changes: int
    commits: int
    commits_unknown: bool
    stash: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        changes = self.changes

        commits = self.commits

        commits_unknown = self.commits_unknown

        stash = self.stash

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "changes": changes,
                "commits": commits,
                "commits_unknown": commits_unknown,
                "stash": stash,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        changes = d.pop("changes")

        commits = d.pop("commits")

        commits_unknown = d.pop("commits_unknown")

        stash = d.pop("stash")

        review_git_changes = cls(
            changes=changes,
            commits=commits,
            commits_unknown=commits_unknown,
            stash=stash,
        )

        review_git_changes.additional_properties = d
        return review_git_changes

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
