from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.work_commit import WorkCommit


T = TypeVar("T", bound="SandboxWork")


@_attrs_define
class SandboxWork:
    """The work of a sandbox as commits.

    Attributes:
        repository (str): The folder of the host repository.
        base (str): The commit that the work starts from.
        commit (str): The newest commit of the work. It is the same as `base` when there is no work.
        commit_count (int): The number of commits after `base`.
        commits (list[WorkCommit]): The newest commits, at most 100.
        uncommitted (int): The number of files that were not in a commit.
        warnings (list[str]): Messages for the user, for example about files that a CI service runs. The paths in them
            are untrusted.
    """

    repository: str
    base: str
    commit: str
    commit_count: int
    commits: list[WorkCommit]
    uncommitted: int
    warnings: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        repository = self.repository

        base = self.base

        commit = self.commit

        commit_count = self.commit_count

        commits = []
        for commits_item_data in self.commits:
            commits_item = commits_item_data.to_dict()
            commits.append(commits_item)

        uncommitted = self.uncommitted

        warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "repository": repository,
                "base": base,
                "commit": commit,
                "commit_count": commit_count,
                "commits": commits,
                "uncommitted": uncommitted,
                "warnings": warnings,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.work_commit import WorkCommit  # noqa: PLC0415

        d = dict(src_dict)
        repository = d.pop("repository")

        base = d.pop("base")

        commit = d.pop("commit")

        commit_count = d.pop("commit_count")

        commits = []
        _commits = d.pop("commits")
        for commits_item_data in _commits:
            commits_item = WorkCommit.from_dict(commits_item_data)

            commits.append(commits_item)

        uncommitted = d.pop("uncommitted")

        warnings = cast(list[str], d.pop("warnings"))

        sandbox_work = cls(
            repository=repository,
            base=base,
            commit=commit,
            commit_count=commit_count,
            commits=commits,
            uncommitted=uncommitted,
            warnings=warnings,
        )

        sandbox_work.additional_properties = d
        return sandbox_work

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
