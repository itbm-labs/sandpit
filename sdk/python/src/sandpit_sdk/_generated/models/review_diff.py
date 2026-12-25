from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.clone_diff import CloneDiff
    from ..models.review_change import ReviewChange
    from ..models.review_git_changes import ReviewGitChanges
    from ..models.review_ignored_changes import ReviewIgnoredChanges
    from ..models.review_totals import ReviewTotals


T = TypeVar("T", bound="ReviewDiff")


@_attrs_define
class ReviewDiff:
    """The changes of a sandbox in review or clone mode.

    Attributes:
        sandbox (str): The name of the sandbox.
        workspace (str): The host workspace.
        changes (list[ReviewChange]):
        totals (ReviewTotals):
        truncated (bool | Unset): True when the sandbox has more changes than the daemon can list. Give paths to see the
            other changes.
        hidden (int | Unset): The number of sandbox entries that are the same as the host entry, and so are not changes.
        git (ReviewGitChanges | Unset): The changes in the `.git` folders of the sandbox that are not in the
            list. They are private to the sandbox, because the daemon never
            applies them. The counts come from the guest, so they are untrusted.
        ignored (ReviewIgnoredChanges | Unset): The changes of the paths that `.gitignore` ignores and that are not in
            the list.
        clone (CloneDiff | Unset): The commits that the changes of a sandbox in clone mode compare. Set only in `clone`
            mode.
        warnings (list[str] | Unset):
    """

    sandbox: str
    workspace: str
    changes: list[ReviewChange]
    totals: ReviewTotals
    truncated: bool | Unset = UNSET
    hidden: int | Unset = UNSET
    git: ReviewGitChanges | Unset = UNSET
    ignored: ReviewIgnoredChanges | Unset = UNSET
    clone: CloneDiff | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sandbox = self.sandbox

        workspace = self.workspace

        changes = []
        for changes_item_data in self.changes:
            changes_item = changes_item_data.to_dict()
            changes.append(changes_item)

        totals = self.totals.to_dict()

        truncated = self.truncated

        hidden = self.hidden

        git: dict[str, Any] | Unset = UNSET
        if not isinstance(self.git, Unset):
            git = self.git.to_dict()

        ignored: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ignored, Unset):
            ignored = self.ignored.to_dict()

        clone: dict[str, Any] | Unset = UNSET
        if not isinstance(self.clone, Unset):
            clone = self.clone.to_dict()

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "sandbox": sandbox,
                "workspace": workspace,
                "changes": changes,
                "totals": totals,
            }
        )
        if truncated is not UNSET:
            field_dict["truncated"] = truncated
        if hidden is not UNSET:
            field_dict["hidden"] = hidden
        if git is not UNSET:
            field_dict["git"] = git
        if ignored is not UNSET:
            field_dict["ignored"] = ignored
        if clone is not UNSET:
            field_dict["clone"] = clone
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.clone_diff import CloneDiff  # noqa: PLC0415
        from ..models.review_change import ReviewChange  # noqa: PLC0415
        from ..models.review_git_changes import ReviewGitChanges  # noqa: PLC0415
        from ..models.review_ignored_changes import ReviewIgnoredChanges  # noqa: PLC0415
        from ..models.review_totals import ReviewTotals  # noqa: PLC0415

        d = dict(src_dict)
        sandbox = d.pop("sandbox")

        workspace = d.pop("workspace")

        changes = []
        _changes = d.pop("changes")
        for changes_item_data in _changes:
            changes_item = ReviewChange.from_dict(changes_item_data)

            changes.append(changes_item)

        totals = ReviewTotals.from_dict(d.pop("totals"))

        truncated = d.pop("truncated", UNSET)

        hidden = d.pop("hidden", UNSET)

        _git = d.pop("git", UNSET)
        git: ReviewGitChanges | Unset
        if isinstance(_git, Unset):
            git = UNSET
        else:
            git = ReviewGitChanges.from_dict(_git)

        _ignored = d.pop("ignored", UNSET)
        ignored: ReviewIgnoredChanges | Unset
        if isinstance(_ignored, Unset):
            ignored = UNSET
        else:
            ignored = ReviewIgnoredChanges.from_dict(_ignored)

        _clone = d.pop("clone", UNSET)
        clone: CloneDiff | Unset
        if isinstance(_clone, Unset):
            clone = UNSET
        else:
            clone = CloneDiff.from_dict(_clone)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        review_diff = cls(
            sandbox=sandbox,
            workspace=workspace,
            changes=changes,
            totals=totals,
            truncated=truncated,
            hidden=hidden,
            git=git,
            ignored=ignored,
            clone=clone,
            warnings=warnings,
        )

        review_diff.additional_properties = d
        return review_diff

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
