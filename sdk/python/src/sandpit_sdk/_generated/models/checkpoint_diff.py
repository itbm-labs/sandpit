from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.checkpoint_changes import CheckpointChanges


T = TypeVar("T", bound="CheckpointDiff")


@_attrs_define
class CheckpointDiff:
    """The changes from one state of a sandbox to another one. A part that the daemon did not compare is not set.

    Attributes:
        from_ (str): The ID of the first checkpoint.
        to (str): The ID of the second checkpoint, or `current` for the state of now.
        disk (CheckpointChanges | Unset):
        review (CheckpointChanges | Unset):
        workspace (CheckpointChanges | Unset):
        patch (str | Unset): The changes of the workspace as a patch in the format of `git diff`. Set only with `patch`.
        patch_truncated (bool | Unset): True when the patch is not complete.
        notes (list[str] | Unset): What the daemon did not compare.
    """

    from_: str
    to: str
    disk: CheckpointChanges | Unset = UNSET
    review: CheckpointChanges | Unset = UNSET
    workspace: CheckpointChanges | Unset = UNSET
    patch: str | Unset = UNSET
    patch_truncated: bool | Unset = UNSET
    notes: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        from_ = self.from_

        to = self.to

        disk: dict[str, Any] | Unset = UNSET
        if not isinstance(self.disk, Unset):
            disk = self.disk.to_dict()

        review: dict[str, Any] | Unset = UNSET
        if not isinstance(self.review, Unset):
            review = self.review.to_dict()

        workspace: dict[str, Any] | Unset = UNSET
        if not isinstance(self.workspace, Unset):
            workspace = self.workspace.to_dict()

        patch = self.patch

        patch_truncated = self.patch_truncated

        notes: list[str] | Unset = UNSET
        if not isinstance(self.notes, Unset):
            notes = self.notes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "from": from_,
                "to": to,
            }
        )
        if disk is not UNSET:
            field_dict["disk"] = disk
        if review is not UNSET:
            field_dict["review"] = review
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if patch is not UNSET:
            field_dict["patch"] = patch
        if patch_truncated is not UNSET:
            field_dict["patch_truncated"] = patch_truncated
        if notes is not UNSET:
            field_dict["notes"] = notes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.checkpoint_changes import CheckpointChanges  # noqa: PLC0415

        d = dict(src_dict)
        from_ = d.pop("from")

        to = d.pop("to")

        _disk = d.pop("disk", UNSET)
        disk: CheckpointChanges | Unset
        if isinstance(_disk, Unset):
            disk = UNSET
        else:
            disk = CheckpointChanges.from_dict(_disk)

        _review = d.pop("review", UNSET)
        review: CheckpointChanges | Unset
        if isinstance(_review, Unset):
            review = UNSET
        else:
            review = CheckpointChanges.from_dict(_review)

        _workspace = d.pop("workspace", UNSET)
        workspace: CheckpointChanges | Unset
        if isinstance(_workspace, Unset):
            workspace = UNSET
        else:
            workspace = CheckpointChanges.from_dict(_workspace)

        patch = d.pop("patch", UNSET)

        patch_truncated = d.pop("patch_truncated", UNSET)

        notes = cast(list[str], d.pop("notes", UNSET))

        checkpoint_diff = cls(
            from_=from_,
            to=to,
            disk=disk,
            review=review,
            workspace=workspace,
            patch=patch,
            patch_truncated=patch_truncated,
            notes=notes,
        )

        checkpoint_diff.additional_properties = d
        return checkpoint_diff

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
