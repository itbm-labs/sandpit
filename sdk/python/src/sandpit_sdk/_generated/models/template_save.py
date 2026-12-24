from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="TemplateSave")


@_attrs_define
class TemplateSave:
    """
    Attributes:
        sandbox (str): Sandbox ID or name.
        ref (str): The reference of the new template, for example `my-template:1`.
        stop (bool | Unset): Stop a running sandbox first, and start it again after the save. Default: False.
        include_workspace (bool | Unset): Also save the workspace. Only for a sandbox in `mountless` or `clone` mode.
            Default: False.
        exclude (list[str] | Unset): Guest paths to leave out of the template.
    """

    sandbox: str
    ref: str
    stop: bool | Unset = False
    include_workspace: bool | Unset = False
    exclude: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sandbox = self.sandbox

        ref = self.ref

        stop = self.stop

        include_workspace = self.include_workspace

        exclude: list[str] | Unset = UNSET
        if not isinstance(self.exclude, Unset):
            exclude = self.exclude

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "sandbox": sandbox,
                "ref": ref,
            }
        )
        if stop is not UNSET:
            field_dict["stop"] = stop
        if include_workspace is not UNSET:
            field_dict["include_workspace"] = include_workspace
        if exclude is not UNSET:
            field_dict["exclude"] = exclude

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        sandbox = d.pop("sandbox")

        ref = d.pop("ref")

        stop = d.pop("stop", UNSET)

        include_workspace = d.pop("include_workspace", UNSET)

        exclude = cast(list[str], d.pop("exclude", UNSET))

        template_save = cls(
            sandbox=sandbox,
            ref=ref,
            stop=stop,
            include_workspace=include_workspace,
            exclude=exclude,
        )

        template_save.additional_properties = d
        return template_save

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
