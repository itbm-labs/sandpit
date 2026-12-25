from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.review_apply_item import ReviewApplyItem
    from ..models.review_git_changes import ReviewGitChanges
    from ..models.review_ignored_changes import ReviewIgnoredChanges


T = TypeVar("T", bound="ReviewApplyResult")


@_attrs_define
class ReviewApplyResult:
    """
    Attributes:
        items (list[ReviewApplyItem]):
        dry_run (bool):
        applied (int):
        refused (int):
        conflicts (int):
        checkpoint (str | Unset): The ID of the checkpoint of the workspace that the daemon made
            before the apply (setting `checkpoints.before_apply`). A restore
            of it undoes the apply.
        checkpoint_warning (str | Unset): Tells which changes a restore of the checkpoint does not undo, or
            why the daemon could not make the checkpoint. Not set when a
            restore undoes the complete apply.
        git (ReviewGitChanges | Unset): The changes in the `.git` folders of the sandbox that are not in the
            list. They are private to the sandbox, because the daemon never
            applies them. The counts come from the guest, so they are untrusted.
        ignored (ReviewIgnoredChanges | Unset): The changes of the paths that `.gitignore` ignores and that are not in
            the list.
    """

    items: list[ReviewApplyItem]
    dry_run: bool
    applied: int
    refused: int
    conflicts: int
    checkpoint: str | Unset = UNSET
    checkpoint_warning: str | Unset = UNSET
    git: ReviewGitChanges | Unset = UNSET
    ignored: ReviewIgnoredChanges | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)

        dry_run = self.dry_run

        applied = self.applied

        refused = self.refused

        conflicts = self.conflicts

        checkpoint = self.checkpoint

        checkpoint_warning = self.checkpoint_warning

        git: dict[str, Any] | Unset = UNSET
        if not isinstance(self.git, Unset):
            git = self.git.to_dict()

        ignored: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ignored, Unset):
            ignored = self.ignored.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "items": items,
                "dry_run": dry_run,
                "applied": applied,
                "refused": refused,
                "conflicts": conflicts,
            }
        )
        if checkpoint is not UNSET:
            field_dict["checkpoint"] = checkpoint
        if checkpoint_warning is not UNSET:
            field_dict["checkpoint_warning"] = checkpoint_warning
        if git is not UNSET:
            field_dict["git"] = git
        if ignored is not UNSET:
            field_dict["ignored"] = ignored

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.review_apply_item import ReviewApplyItem  # noqa: PLC0415
        from ..models.review_git_changes import ReviewGitChanges  # noqa: PLC0415
        from ..models.review_ignored_changes import ReviewIgnoredChanges  # noqa: PLC0415

        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in _items:
            items_item = ReviewApplyItem.from_dict(items_item_data)

            items.append(items_item)

        dry_run = d.pop("dry_run")

        applied = d.pop("applied")

        refused = d.pop("refused")

        conflicts = d.pop("conflicts")

        checkpoint = d.pop("checkpoint", UNSET)

        checkpoint_warning = d.pop("checkpoint_warning", UNSET)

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

        review_apply_result = cls(
            items=items,
            dry_run=dry_run,
            applied=applied,
            refused=refused,
            conflicts=conflicts,
            checkpoint=checkpoint,
            checkpoint_warning=checkpoint_warning,
            git=git,
            ignored=ignored,
        )

        review_apply_result.additional_properties = d
        return review_apply_result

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
