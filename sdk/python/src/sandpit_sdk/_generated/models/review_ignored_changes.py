from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.review_ignored_path import ReviewIgnoredPath


T = TypeVar("T", bound="ReviewIgnoredChanges")


@_attrs_define
class ReviewIgnoredChanges:
    """The changes of the paths that `.gitignore` ignores and that are not in the list.

    Attributes:
        changes (int): The number of changes.
        paths (list[ReviewIgnoredPath]): The ignored paths with the most changes, for example `node_modules`. They come
            from the guest, so they are untrusted.
        more_paths (int): The number of ignored paths that are not in `paths`.
    """

    changes: int
    paths: list[ReviewIgnoredPath]
    more_paths: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        changes = self.changes

        paths = []
        for paths_item_data in self.paths:
            paths_item = paths_item_data.to_dict()
            paths.append(paths_item)

        more_paths = self.more_paths

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "changes": changes,
                "paths": paths,
                "more_paths": more_paths,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.review_ignored_path import ReviewIgnoredPath  # noqa: PLC0415

        d = dict(src_dict)
        changes = d.pop("changes")

        paths = []
        _paths = d.pop("paths")
        for paths_item_data in _paths:
            paths_item = ReviewIgnoredPath.from_dict(paths_item_data)

            paths.append(paths_item)

        more_paths = d.pop("more_paths")

        review_ignored_changes = cls(
            changes=changes,
            paths=paths,
            more_paths=more_paths,
        )

        review_ignored_changes.additional_properties = d
        return review_ignored_changes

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
