from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.driver_plugin_state import DriverPluginState
from ..types import UNSET, Unset

T = TypeVar("T", bound="DriverPlugin")


@_attrs_define
class DriverPlugin:
    """
    Attributes:
        name (str): The backend name of the plug-in.
        path (str):
        sha256 (str): The SHA-256 of the plug-in program that the settings give.
        state (DriverPluginState):
        error (str | Unset):
        capabilities (list[str] | Unset):
        kind (str | Unset): The type of isolation that the plug-in reports, for example `microvm`.
    """

    name: str
    path: str
    sha256: str
    state: DriverPluginState
    error: str | Unset = UNSET
    capabilities: list[str] | Unset = UNSET
    kind: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        path = self.path

        sha256 = self.sha256

        state = self.state.value

        error = self.error

        capabilities: list[str] | Unset = UNSET
        if not isinstance(self.capabilities, Unset):
            capabilities = self.capabilities

        kind = self.kind

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "path": path,
                "sha256": sha256,
                "state": state,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if capabilities is not UNSET:
            field_dict["capabilities"] = capabilities
        if kind is not UNSET:
            field_dict["kind"] = kind

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        path = d.pop("path")

        sha256 = d.pop("sha256")

        state = DriverPluginState(d.pop("state"))

        error = d.pop("error", UNSET)

        capabilities = cast(list[str], d.pop("capabilities", UNSET))

        kind = d.pop("kind", UNSET)

        driver_plugin = cls(
            name=name,
            path=path,
            sha256=sha256,
            state=state,
            error=error,
            capabilities=capabilities,
            kind=kind,
        )

        driver_plugin.additional_properties = d
        return driver_plugin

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
