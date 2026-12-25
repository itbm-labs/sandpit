from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.checkpoint_change_kind import CheckpointChangeKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="CheckpointChange")


@_attrs_define
class CheckpointChange:
    """One changed path. The path can come from the sandbox, so it is untrusted.

    Attributes:
        path (str): A guest path for the disk, and a path relative to the workspace for the other parts.
        kind (CheckpointChangeKind):
        dir_ (bool | Unset): True for a folder.
        old_size (int | Unset): The size of the file in the first state in bytes.
        new_size (int | Unset): The size of the file in the second state in bytes.
        binary (bool | Unset): True for a file of the workspace that is not text.
        lines_added (int | Unset): The number of added lines of a text file of the workspace.
        lines_deleted (int | Unset): The number of deleted lines of a text file of the workspace.
        old_mode (int | Unset): The permission bits in the first state, for example 420 (octal
            0644). Set only when the daemon knows that the permission bits
            changed. The copy of the workspace knows only if a file is
            executable (0755) or not (0644).
        new_mode (int | Unset): The permission bits in the second state. Set together with `old_mode`.
    """

    path: str
    kind: CheckpointChangeKind
    dir_: bool | Unset = UNSET
    old_size: int | Unset = UNSET
    new_size: int | Unset = UNSET
    binary: bool | Unset = UNSET
    lines_added: int | Unset = UNSET
    lines_deleted: int | Unset = UNSET
    old_mode: int | Unset = UNSET
    new_mode: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def dir(self) -> bool | Unset:
        """The JSON name of the field dir_ (read-only)."""
        return self.dir_

    def to_dict(self) -> dict[str, Any]:
        path = self.path

        kind = self.kind.value

        dir_ = self.dir_

        old_size = self.old_size

        new_size = self.new_size

        binary = self.binary

        lines_added = self.lines_added

        lines_deleted = self.lines_deleted

        old_mode = self.old_mode

        new_mode = self.new_mode

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "path": path,
                "kind": kind,
            }
        )
        if dir_ is not UNSET:
            field_dict["dir"] = dir_
        if old_size is not UNSET:
            field_dict["old_size"] = old_size
        if new_size is not UNSET:
            field_dict["new_size"] = new_size
        if binary is not UNSET:
            field_dict["binary"] = binary
        if lines_added is not UNSET:
            field_dict["lines_added"] = lines_added
        if lines_deleted is not UNSET:
            field_dict["lines_deleted"] = lines_deleted
        if old_mode is not UNSET:
            field_dict["old_mode"] = old_mode
        if new_mode is not UNSET:
            field_dict["new_mode"] = new_mode

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        path = d.pop("path")

        kind = CheckpointChangeKind(d.pop("kind"))

        dir_ = d.pop("dir", UNSET)

        old_size = d.pop("old_size", UNSET)

        new_size = d.pop("new_size", UNSET)

        binary = d.pop("binary", UNSET)

        lines_added = d.pop("lines_added", UNSET)

        lines_deleted = d.pop("lines_deleted", UNSET)

        old_mode = d.pop("old_mode", UNSET)

        new_mode = d.pop("new_mode", UNSET)

        checkpoint_change = cls(
            path=path,
            kind=kind,
            dir_=dir_,
            old_size=old_size,
            new_size=new_size,
            binary=binary,
            lines_added=lines_added,
            lines_deleted=lines_deleted,
            old_mode=old_mode,
            new_mode=new_mode,
        )

        checkpoint_change.additional_properties = d
        return checkpoint_change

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
