from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.review_expect import ReviewExpect


T = TypeVar("T", bound="ReviewApply")


@_attrs_define
class ReviewApply:
    """
    Attributes:
        paths (list[str] | Unset): The changes to apply, as paths or folders relative to the workspace. Empty means all
            changes.
        discard (bool | Unset): Discard the selected changes, and do not apply them. They leave
            the diff at once. The next start of the sandbox removes them, so
            the sandbox sees the host files again.
             Default: False.
        dry_run (bool | Unset): Check the changes and tell what the daemon would do. Write nothing. Default: False.
        overwrite (bool | Unset): Apply also the changes that are in conflict with the host. It does not work with
            `merge` and `skip_conflicts`. Default: False.
        merge (bool | Unset): Merge the text files that the host and the sandbox changed, as
            `git merge-file` does. The merge starts from the version of the
            file that the sandbox started from. When both sides changed the
            same lines, or the daemon does not have that version, the change
            stays in conflict.
        conflict_markers (bool | Unset): Write also the merged files that have changes to the same lines.
            Such a file has both versions between conflict markers. It needs
            `merge`.
        skip_conflicts (bool | Unset): Leave out the changes that are in conflict, and the changes that need them, and
            apply the others.
        ignored (bool | Unset): Select also the changes of the paths that `.gitignore` ignores. Without it, the daemon
            leaves them out, unless an item of `paths` is such a path.
        expect (list[ReviewExpect] | Unset): The changes that you saw, with their digests. When `expect` has
            an item for a folder of `paths`, give an item for each change in
            the folder: a change with no item is then in conflict, and
            `overwrite` does not apply it.
    """

    paths: list[str] | Unset = UNSET
    discard: bool | Unset = False
    dry_run: bool | Unset = False
    overwrite: bool | Unset = False
    merge: bool | Unset = UNSET
    conflict_markers: bool | Unset = UNSET
    skip_conflicts: bool | Unset = UNSET
    ignored: bool | Unset = UNSET
    expect: list[ReviewExpect] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        paths: list[str] | Unset = UNSET
        if not isinstance(self.paths, Unset):
            paths = self.paths

        discard = self.discard

        dry_run = self.dry_run

        overwrite = self.overwrite

        merge = self.merge

        conflict_markers = self.conflict_markers

        skip_conflicts = self.skip_conflicts

        ignored = self.ignored

        expect: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.expect, Unset):
            expect = []
            for expect_item_data in self.expect:
                expect_item = expect_item_data.to_dict()
                expect.append(expect_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if paths is not UNSET:
            field_dict["paths"] = paths
        if discard is not UNSET:
            field_dict["discard"] = discard
        if dry_run is not UNSET:
            field_dict["dry_run"] = dry_run
        if overwrite is not UNSET:
            field_dict["overwrite"] = overwrite
        if merge is not UNSET:
            field_dict["merge"] = merge
        if conflict_markers is not UNSET:
            field_dict["conflict_markers"] = conflict_markers
        if skip_conflicts is not UNSET:
            field_dict["skip_conflicts"] = skip_conflicts
        if ignored is not UNSET:
            field_dict["ignored"] = ignored
        if expect is not UNSET:
            field_dict["expect"] = expect

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.review_expect import ReviewExpect  # noqa: PLC0415

        d = dict(src_dict)
        paths = cast(list[str], d.pop("paths", UNSET))

        discard = d.pop("discard", UNSET)

        dry_run = d.pop("dry_run", UNSET)

        overwrite = d.pop("overwrite", UNSET)

        merge = d.pop("merge", UNSET)

        conflict_markers = d.pop("conflict_markers", UNSET)

        skip_conflicts = d.pop("skip_conflicts", UNSET)

        ignored = d.pop("ignored", UNSET)

        _expect = d.pop("expect", UNSET)
        expect: list[ReviewExpect] | Unset = UNSET
        if _expect is not UNSET:
            expect = []
            for expect_item_data in _expect:
                expect_item = ReviewExpect.from_dict(expect_item_data)

                expect.append(expect_item)

        review_apply = cls(
            paths=paths,
            discard=discard,
            dry_run=dry_run,
            overwrite=overwrite,
            merge=merge,
            conflict_markers=conflict_markers,
            skip_conflicts=skip_conflicts,
            ignored=ignored,
            expect=expect,
        )

        review_apply.additional_properties = d
        return review_apply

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
