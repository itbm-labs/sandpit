from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.sandbox_work import SandboxWork


T = TypeVar("T", bound="TaskResult")


@_attrs_define
class TaskResult:
    """
    Attributes:
        work (SandboxWork): The work of a sandbox as commits.
        files (int): The number of changed files.
        lines_added (int):
        lines_deleted (int):
    """

    work: SandboxWork
    files: int
    lines_added: int
    lines_deleted: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        work = self.work.to_dict()

        files = self.files

        lines_added = self.lines_added

        lines_deleted = self.lines_deleted

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "work": work,
                "files": files,
                "lines_added": lines_added,
                "lines_deleted": lines_deleted,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_work import SandboxWork  # noqa: PLC0415

        d = dict(src_dict)
        work = SandboxWork.from_dict(d.pop("work"))

        files = d.pop("files")

        lines_added = d.pop("lines_added")

        lines_deleted = d.pop("lines_deleted")

        task_result = cls(
            work=work,
            files=files,
            lines_added=lines_added,
            lines_deleted=lines_deleted,
        )

        task_result.additional_properties = d
        return task_result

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
