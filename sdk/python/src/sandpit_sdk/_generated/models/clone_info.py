from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.clone_branch import CloneBranch


T = TypeVar("T", bound="CloneInfo")


@_attrs_define
class CloneInfo:
    """The clone of a sandbox in `clone` mode. Set only in `clone` mode.

    Attributes:
        source (str): The host repository. The guest gets it read-only at `/run/sandbox/source`.
        remote (str): The name of the remote in the host repository, `sandpit-<name>`.
        path (str): The path of the clone in the guest.
        ready (bool): True when the clone is complete. The daemon makes the clone at the first start.
        origin (str | Unset): The URL of the remote `origin` in the clone, with no credentials. Not set when the clone
            got no `origin`.
        checked_at (datetime.datetime | Unset): The time of the last check of the clone. The numbers of the fields below
            are from this check.
        unchecked (bool | Unset): True when the clone can have more commits and changes than the
            numbers tell: the sandbox runs, or the daemon could not check
            the clone before the stop.
        unfetched_commits (int | Unset): The number of commits that are only on the disk of the sandbox. They are lost
            when you remove the sandbox.
        unmerged_commits (int | Unset): The number of commits that the host repository has only in the branches of
            `remote`.
        uncommitted_files (int | Unset): The number of files in the clone with changes that are not committed. They are
            lost when you remove the sandbox. A file that the daemon copied from the host does not count while it has the
            same content.
        stashes (int | Unset): The number of Git stash entries in the clone. They are lost when you remove the sandbox.
        branch (str | Unset): The branch of the clone. Not set when the HEAD of the clone is detached.
        head (str | Unset): The commit ID of the HEAD of the clone.
        branches (list[CloneBranch] | Unset): The branches of the clone. The commits that no branch has come
            under a name that Sandpit makes: `tags/<tag>` for a new tag, and
            `detached-HEAD` for a detached HEAD. Not set when the clone has
            more than 200 branches.
        note (str | Unset): Why the last check of the clone, or the last automatic fetch of its commits, did not work,
            or why there was no fetch.
    """

    source: str
    remote: str
    path: str
    ready: bool
    origin: str | Unset = UNSET
    checked_at: datetime.datetime | Unset = UNSET
    unchecked: bool | Unset = UNSET
    unfetched_commits: int | Unset = UNSET
    unmerged_commits: int | Unset = UNSET
    uncommitted_files: int | Unset = UNSET
    stashes: int | Unset = UNSET
    branch: str | Unset = UNSET
    head: str | Unset = UNSET
    branches: list[CloneBranch] | Unset = UNSET
    note: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        source = self.source

        remote = self.remote

        path = self.path

        ready = self.ready

        origin = self.origin

        checked_at: str | Unset = UNSET
        if not isinstance(self.checked_at, Unset):
            checked_at = self.checked_at.isoformat()

        unchecked = self.unchecked

        unfetched_commits = self.unfetched_commits

        unmerged_commits = self.unmerged_commits

        uncommitted_files = self.uncommitted_files

        stashes = self.stashes

        branch = self.branch

        head = self.head

        branches: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.branches, Unset):
            branches = []
            for branches_item_data in self.branches:
                branches_item = branches_item_data.to_dict()
                branches.append(branches_item)

        note = self.note

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "source": source,
                "remote": remote,
                "path": path,
                "ready": ready,
            }
        )
        if origin is not UNSET:
            field_dict["origin"] = origin
        if checked_at is not UNSET:
            field_dict["checked_at"] = checked_at
        if unchecked is not UNSET:
            field_dict["unchecked"] = unchecked
        if unfetched_commits is not UNSET:
            field_dict["unfetched_commits"] = unfetched_commits
        if unmerged_commits is not UNSET:
            field_dict["unmerged_commits"] = unmerged_commits
        if uncommitted_files is not UNSET:
            field_dict["uncommitted_files"] = uncommitted_files
        if stashes is not UNSET:
            field_dict["stashes"] = stashes
        if branch is not UNSET:
            field_dict["branch"] = branch
        if head is not UNSET:
            field_dict["head"] = head
        if branches is not UNSET:
            field_dict["branches"] = branches
        if note is not UNSET:
            field_dict["note"] = note

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.clone_branch import CloneBranch  # noqa: PLC0415

        d = dict(src_dict)
        source = d.pop("source")

        remote = d.pop("remote")

        path = d.pop("path")

        ready = d.pop("ready")

        origin = d.pop("origin", UNSET)

        _checked_at = d.pop("checked_at", UNSET)
        checked_at: datetime.datetime | Unset
        if isinstance(_checked_at, Unset):
            checked_at = UNSET
        else:
            checked_at = datetime.datetime.fromisoformat(_checked_at)

        unchecked = d.pop("unchecked", UNSET)

        unfetched_commits = d.pop("unfetched_commits", UNSET)

        unmerged_commits = d.pop("unmerged_commits", UNSET)

        uncommitted_files = d.pop("uncommitted_files", UNSET)

        stashes = d.pop("stashes", UNSET)

        branch = d.pop("branch", UNSET)

        head = d.pop("head", UNSET)

        _branches = d.pop("branches", UNSET)
        branches: list[CloneBranch] | Unset = UNSET
        if _branches is not UNSET:
            branches = []
            for branches_item_data in _branches:
                branches_item = CloneBranch.from_dict(branches_item_data)

                branches.append(branches_item)

        note = d.pop("note", UNSET)

        clone_info = cls(
            source=source,
            remote=remote,
            path=path,
            ready=ready,
            origin=origin,
            checked_at=checked_at,
            unchecked=unchecked,
            unfetched_commits=unfetched_commits,
            unmerged_commits=unmerged_commits,
            uncommitted_files=uncommitted_files,
            stashes=stashes,
            branch=branch,
            head=head,
            branches=branches,
            note=note,
        )

        clone_info.additional_properties = d
        return clone_info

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
