from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.sandbox_work import SandboxWork


T = TypeVar("T", bound="SandboxBranch")


@_attrs_define
class SandboxBranch:
    """
    Attributes:
        branch (str): The name of the branch. Empty when there is no work.
        created (bool): True when the branch is new.
        moved (bool): True when the branch moved forward.
        work (SandboxWork): The work of a sandbox as commits.
    """

    branch: str
    created: bool
    moved: bool
    work: SandboxWork
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        branch = self.branch

        created = self.created

        moved = self.moved

        work = self.work.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "branch": branch,
                "created": created,
                "moved": moved,
                "work": work,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_work import SandboxWork  # noqa: PLC0415

        d = dict(src_dict)
        branch = d.pop("branch")

        created = d.pop("created")

        moved = d.pop("moved")

        work = SandboxWork.from_dict(d.pop("work"))

        sandbox_branch = cls(
            branch=branch,
            created=created,
            moved=moved,
            work=work,
        )

        sandbox_branch.additional_properties = d
        return sandbox_branch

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
