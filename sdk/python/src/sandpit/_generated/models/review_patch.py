from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.review_expect import ReviewExpect


T = TypeVar("T", bound="ReviewPatch")


@_attrs_define
class ReviewPatch:
    """
    Attributes:
        paths (list[str] | Unset): Show only the changes at these paths, or in these folders, relative to the workspace
            or absolute in the workspace. Empty means all changes.
        context (int | Unset): The number of context lines around each change. Default: 3.
        binary (bool | Unset): Put the content of the binary files in the patch, as `git diff --binary` does. Default:
            False.
        git (bool | Unset): Also show the changes in the `.git` folders. The patch then has no part for them, because
            the daemon never applies them. Default: False.
        ignored (bool | Unset): Also show the changes of the paths that `.gitignore` ignores. Default: False.
        expect (list[ReviewExpect] | Unset): The digests of the changes that the client saw. With items, each change of
            the patch must be one of them, with the same digests.
    """

    paths: list[str] | Unset = UNSET
    context: int | Unset = 3
    binary: bool | Unset = False
    git: bool | Unset = False
    ignored: bool | Unset = False
    expect: list[ReviewExpect] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        paths: list[str] | Unset = UNSET
        if not isinstance(self.paths, Unset):
            paths = self.paths

        context = self.context

        binary = self.binary

        git = self.git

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
        if context is not UNSET:
            field_dict["context"] = context
        if binary is not UNSET:
            field_dict["binary"] = binary
        if git is not UNSET:
            field_dict["git"] = git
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

        context = d.pop("context", UNSET)

        binary = d.pop("binary", UNSET)

        git = d.pop("git", UNSET)

        ignored = d.pop("ignored", UNSET)

        _expect = d.pop("expect", UNSET)
        expect: list[ReviewExpect] | Unset = UNSET
        if _expect is not UNSET:
            expect = []
            for expect_item_data in _expect:
                expect_item = ReviewExpect.from_dict(expect_item_data)

                expect.append(expect_item)

        review_patch = cls(
            paths=paths,
            context=context,
            binary=binary,
            git=git,
            ignored=ignored,
            expect=expect,
        )

        review_patch.additional_properties = d
        return review_patch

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
