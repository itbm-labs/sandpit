from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretHelper")


@_attrs_define
class SecretHelper:
    """
    Attributes:
        name (str):
        path (str): The path of the helper program.
        version (str | Unset): The output of the verb `version`.
        problem (str | Unset): Why the daemon does not run the program, for example because
            other users can write to it. A helper with no problem has no
            value. Only a client with the scope `admin` gets the paths of
            the host in the text.
    """

    name: str
    path: str
    version: str | Unset = UNSET
    problem: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        path = self.path

        version = self.version

        problem = self.problem

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "path": path,
            }
        )
        if version is not UNSET:
            field_dict["version"] = version
        if problem is not UNSET:
            field_dict["problem"] = problem

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        path = d.pop("path")

        version = d.pop("version", UNSET)

        problem = d.pop("problem", UNSET)

        secret_helper = cls(
            name=name,
            path=path,
            version=version,
            problem=problem,
        )

        secret_helper.additional_properties = d
        return secret_helper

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
