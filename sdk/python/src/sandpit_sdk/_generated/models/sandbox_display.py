from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_display_state import SandboxDisplayState
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxDisplay")


@_attrs_define
class SandboxDisplay:
    """The virtual display of a sandbox.

    Attributes:
        sandbox (str): The sandbox name.
        enabled (bool): True when the sandbox has a display.
        state (SandboxDisplayState): `off`: the sandbox does not run, or has no display. `starting`:
            the VNC server starts. `ready`: the VNC server accepts viewers.
            `failed`: the VNC server cannot start, for example because the
            template has no X server with VNC. The guest agent tries again.
        viewers (int): The number of open viewer connections.
        width (int | Unset): The screen width. Not set when the sandbox has no display.
        height (int | Unset): The screen height. Not set when the sandbox has no display.
        server (str | Unset): The programs of the display, for example `Xvnc`.
        restarts (int | Unset): The restarts of the VNC server since the start of the sandbox.
        error (str | Unset): Why the VNC server is not ready.
    """

    sandbox: str
    enabled: bool
    state: SandboxDisplayState
    viewers: int
    width: int | Unset = UNSET
    height: int | Unset = UNSET
    server: str | Unset = UNSET
    restarts: int | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sandbox = self.sandbox

        enabled = self.enabled

        state = self.state.value

        viewers = self.viewers

        width = self.width

        height = self.height

        server = self.server

        restarts = self.restarts

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "sandbox": sandbox,
                "enabled": enabled,
                "state": state,
                "viewers": viewers,
            }
        )
        if width is not UNSET:
            field_dict["width"] = width
        if height is not UNSET:
            field_dict["height"] = height
        if server is not UNSET:
            field_dict["server"] = server
        if restarts is not UNSET:
            field_dict["restarts"] = restarts
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        sandbox = d.pop("sandbox")

        enabled = d.pop("enabled")

        state = SandboxDisplayState(d.pop("state"))

        viewers = d.pop("viewers")

        width = d.pop("width", UNSET)

        height = d.pop("height", UNSET)

        server = d.pop("server", UNSET)

        restarts = d.pop("restarts", UNSET)

        error = d.pop("error", UNSET)

        sandbox_display = cls(
            sandbox=sandbox,
            enabled=enabled,
            state=state,
            viewers=viewers,
            width=width,
            height=height,
            server=server,
            restarts=restarts,
            error=error,
        )

        sandbox_display.additional_properties = d
        return sandbox_display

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
