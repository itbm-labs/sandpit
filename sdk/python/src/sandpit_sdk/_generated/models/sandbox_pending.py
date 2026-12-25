from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.mount import Mount
    from ..models.resources import Resources


T = TypeVar("T", bound="SandboxPending")


@_attrs_define
class SandboxPending:
    """Settings of an update that wait for the next start of the sandbox. A
    field that is not set does not change. `resources` has only the limits
    that change. `mounts` and `shadows` have the full new lists, and
    `shadow_files` has the items of the new `shadows` that are files.

        Attributes:
            resources (Resources | Unset):
            mounts (list[Mount] | Unset):
            shadows (list[str] | Unset):
            shadow_files (list[str] | Unset):
            env (list[str] | Unset): The names of the environment variables that change. The values never show.
    """

    resources: Resources | Unset = UNSET
    mounts: list[Mount] | Unset = UNSET
    shadows: list[str] | Unset = UNSET
    shadow_files: list[str] | Unset = UNSET
    env: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        mounts: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.mounts, Unset):
            mounts = []
            for mounts_item_data in self.mounts:
                mounts_item = mounts_item_data.to_dict()
                mounts.append(mounts_item)

        shadows: list[str] | Unset = UNSET
        if not isinstance(self.shadows, Unset):
            shadows = self.shadows

        shadow_files: list[str] | Unset = UNSET
        if not isinstance(self.shadow_files, Unset):
            shadow_files = self.shadow_files

        env: list[str] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if resources is not UNSET:
            field_dict["resources"] = resources
        if mounts is not UNSET:
            field_dict["mounts"] = mounts
        if shadows is not UNSET:
            field_dict["shadows"] = shadows
        if shadow_files is not UNSET:
            field_dict["shadow_files"] = shadow_files
        if env is not UNSET:
            field_dict["env"] = env

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415

        d = dict(src_dict)
        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        _mounts = d.pop("mounts", UNSET)
        mounts: list[Mount] | Unset = UNSET
        if _mounts is not UNSET:
            mounts = []
            for mounts_item_data in _mounts:
                mounts_item = Mount.from_dict(mounts_item_data)

                mounts.append(mounts_item)

        shadows = cast(list[str], d.pop("shadows", UNSET))

        shadow_files = cast(list[str], d.pop("shadow_files", UNSET))

        env = cast(list[str], d.pop("env", UNSET))

        sandbox_pending = cls(
            resources=resources,
            mounts=mounts,
            shadows=shadows,
            shadow_files=shadow_files,
            env=env,
        )

        sandbox_pending.additional_properties = d
        return sandbox_pending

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
