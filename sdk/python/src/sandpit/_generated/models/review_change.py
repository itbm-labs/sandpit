from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.review_change_kind import ReviewChangeKind
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.review_side import ReviewSide


T = TypeVar("T", bound="ReviewChange")


@_attrs_define
class ReviewChange:
    """One change of a sandbox in review mode. The path and the `new` side come from the guest, so they are untrusted.

    Attributes:
        path (str): The path relative to the workspace.
        kind (ReviewChangeKind): `added`: the host has no entry at the path. `modified`: the content
            or the mode is not the same. `deleted`: the sandbox removed the
            entry. `type_changed`: for example a file became a folder or a
            symbolic link.
        old (ReviewSide | Unset): One side of a change: the host entry (`old`) or the sandbox entry
            (`new`). The `new` side comes from the guest, so it is untrusted.
        new (ReviewSide | Unset): One side of a change: the host entry (`old`) or the sandbox entry
            (`new`). The `new` side comes from the guest, so it is untrusted.
        binary (bool | Unset): True when the daemon shows no line diff for the file, because it is binary or too large.
        lines_added (int | Unset): The number of added lines. Set only with `stat`.
        lines_deleted (int | Unset): The number of deleted lines. Set only with `stat`.
        conflict (str | Unset): Why the change is in conflict with the host, for example "the host file changed after
            the sandbox read it". Empty when there is no conflict.
        refused (str | Unset): Why the daemon never applies the change, for example a symbolic link that points out of
            the workspace. Empty when the change can be applied.
        notes (list[str] | Unset): Things to check before you apply the change: `mode` (the mode
            changed), `executable` (the change adds the execute bit),
            `setuid-dropped` (apply removes a set-user-ID or set-group-ID
            bit), `host-code` (a file that host tools can run, for example
            `Makefile` or `.envrc`) and `large`.
        old_digest (str | Unset): The digest of the host entry, as `sha256:<hex>` (of the target for a symbolic link),
            or `absent`. Give it back in `ReviewApply.expect`.
        new_digest (str | Unset): The digest of the sandbox entry, in the same form as `old_digest`.
    """

    path: str
    kind: ReviewChangeKind
    old: ReviewSide | Unset = UNSET
    new: ReviewSide | Unset = UNSET
    binary: bool | Unset = UNSET
    lines_added: int | Unset = UNSET
    lines_deleted: int | Unset = UNSET
    conflict: str | Unset = UNSET
    refused: str | Unset = UNSET
    notes: list[str] | Unset = UNSET
    old_digest: str | Unset = UNSET
    new_digest: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        path = self.path

        kind = self.kind.value

        old: dict[str, Any] | Unset = UNSET
        if not isinstance(self.old, Unset):
            old = self.old.to_dict()

        new: dict[str, Any] | Unset = UNSET
        if not isinstance(self.new, Unset):
            new = self.new.to_dict()

        binary = self.binary

        lines_added = self.lines_added

        lines_deleted = self.lines_deleted

        conflict = self.conflict

        refused = self.refused

        notes: list[str] | Unset = UNSET
        if not isinstance(self.notes, Unset):
            notes = self.notes

        old_digest = self.old_digest

        new_digest = self.new_digest

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "path": path,
                "kind": kind,
            }
        )
        if old is not UNSET:
            field_dict["old"] = old
        if new is not UNSET:
            field_dict["new"] = new
        if binary is not UNSET:
            field_dict["binary"] = binary
        if lines_added is not UNSET:
            field_dict["lines_added"] = lines_added
        if lines_deleted is not UNSET:
            field_dict["lines_deleted"] = lines_deleted
        if conflict is not UNSET:
            field_dict["conflict"] = conflict
        if refused is not UNSET:
            field_dict["refused"] = refused
        if notes is not UNSET:
            field_dict["notes"] = notes
        if old_digest is not UNSET:
            field_dict["old_digest"] = old_digest
        if new_digest is not UNSET:
            field_dict["new_digest"] = new_digest

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.review_side import ReviewSide  # noqa: PLC0415

        d = dict(src_dict)
        path = d.pop("path")

        kind = ReviewChangeKind(d.pop("kind"))

        _old = d.pop("old", UNSET)
        old: ReviewSide | Unset
        if isinstance(_old, Unset):
            old = UNSET
        else:
            old = ReviewSide.from_dict(_old)

        _new = d.pop("new", UNSET)
        new: ReviewSide | Unset
        if isinstance(_new, Unset):
            new = UNSET
        else:
            new = ReviewSide.from_dict(_new)

        binary = d.pop("binary", UNSET)

        lines_added = d.pop("lines_added", UNSET)

        lines_deleted = d.pop("lines_deleted", UNSET)

        conflict = d.pop("conflict", UNSET)

        refused = d.pop("refused", UNSET)

        notes = cast(list[str], d.pop("notes", UNSET))

        old_digest = d.pop("old_digest", UNSET)

        new_digest = d.pop("new_digest", UNSET)

        review_change = cls(
            path=path,
            kind=kind,
            old=old,
            new=new,
            binary=binary,
            lines_added=lines_added,
            lines_deleted=lines_deleted,
            conflict=conflict,
            refused=refused,
            notes=notes,
            old_digest=old_digest,
            new_digest=new_digest,
        )

        review_change.additional_properties = d
        return review_change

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
