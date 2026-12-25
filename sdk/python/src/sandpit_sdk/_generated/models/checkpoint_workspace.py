from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CheckpointWorkspace")


@_attrs_define
class CheckpointWorkspace:
    """The copy of the host workspace.

    Attributes:
        path (str): The workspace folder on the host.
        files (int): The number of files.
        bytes_ (int): The size of the files.
        head (str | Unset): The commit of the user at that time. Not set for a folder that is not in a Git repository.
        branch (str | Unset): The branch of the user at that time.
        skipped (int | Unset): The number of paths that the copy cannot hold. The files that Git ignores do not count.
    """

    path: str
    files: int
    bytes_: int
    head: str | Unset = UNSET
    branch: str | Unset = UNSET
    skipped: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def bytes(self) -> int:
        """The JSON name of the field bytes_ (read-only)."""
        return self.bytes_

    def to_dict(self) -> dict[str, Any]:
        path = self.path

        files = self.files

        bytes_ = self.bytes_

        head = self.head

        branch = self.branch

        skipped = self.skipped

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "path": path,
                "files": files,
                "bytes": bytes_,
            }
        )
        if head is not UNSET:
            field_dict["head"] = head
        if branch is not UNSET:
            field_dict["branch"] = branch
        if skipped is not UNSET:
            field_dict["skipped"] = skipped

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        path = d.pop("path")

        files = d.pop("files")

        bytes_ = d.pop("bytes")

        head = d.pop("head", UNSET)

        branch = d.pop("branch", UNSET)

        skipped = d.pop("skipped", UNSET)

        checkpoint_workspace = cls(
            path=path,
            files=files,
            bytes_=bytes_,
            head=head,
            branch=branch,
            skipped=skipped,
        )

        checkpoint_workspace.additional_properties = d
        return checkpoint_workspace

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
