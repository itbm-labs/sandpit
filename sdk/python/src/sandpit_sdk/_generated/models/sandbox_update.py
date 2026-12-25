from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.restart_policy import RestartPolicy
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.mount import Mount
    from ..models.resources import Resources
    from ..models.sandbox_update_env import SandboxUpdateEnv
    from ..models.sandbox_update_labels import SandboxUpdateLabels


T = TypeVar("T", bound="SandboxUpdate")


@_attrs_define
class SandboxUpdate:
    """The settings to change. A field that is not set does not change.

    Attributes:
        resources (Resources | Unset):
        env (SandboxUpdateEnv | Unset): Environment variables to set, by name.
        remove_env (list[str] | Unset): Names of environment variables to remove.
        add_mounts (list[Mount] | Unset): Mounts to add. A mount with the guest path of an extra mount replaces that
            mount.
        allow_sensitive_folders (bool | Unset): See `SandboxCreate`. It is for the folders in `add_mounts`. The
            default is false.
        remove_mounts (list[str] | Unset): Guest paths of the extra mounts to remove.
        add_shadows (list[str] | Unset): Workspace-relative paths that get a sandbox-local folder or file, as `shadows`
            of a create. A pattern gives a shadow to each path that matches at the update.
        remove_shadows (list[str] | Unset): Shadow folders and files to remove, as workspace-relative or guest
            paths, not patterns. The guest then sees the folder or the file of
            the host. The data of the shadow stays, and comes back when you add
            the shadow again.
        restart_policy (RestartPolicy | Unset): What the daemon does when it starts and the sandbox does not run, for
            example after a restart of the computer. `no`: the sandbox stays
            stopped. `unless-stopped`: the daemon starts the sandbox when it ran
            before and nobody stopped it.
        idle_timeout_seconds (int | Unset): See `SandboxCreate`. 0 turns the idle timeout off.
        auto_remove (bool | Unset): See `SandboxCreate`.
        labels (SandboxUpdateLabels | Unset): Labels to set, by key, with the rules of `SandboxCreate`. The
            other labels stay. They apply at once. The daemon has the
            function `update-labels`.
        remove_labels (list[str] | Unset): Keys of labels to remove. A key that the sandbox does not have is not an
            error.
    """

    resources: Resources | Unset = UNSET
    env: SandboxUpdateEnv | Unset = UNSET
    remove_env: list[str] | Unset = UNSET
    add_mounts: list[Mount] | Unset = UNSET
    allow_sensitive_folders: bool | Unset = UNSET
    remove_mounts: list[str] | Unset = UNSET
    add_shadows: list[str] | Unset = UNSET
    remove_shadows: list[str] | Unset = UNSET
    restart_policy: RestartPolicy | Unset = UNSET
    idle_timeout_seconds: int | Unset = UNSET
    auto_remove: bool | Unset = UNSET
    labels: SandboxUpdateLabels | Unset = UNSET
    remove_labels: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        resources: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resources, Unset):
            resources = self.resources.to_dict()

        env: dict[str, Any] | Unset = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        remove_env: list[str] | Unset = UNSET
        if not isinstance(self.remove_env, Unset):
            remove_env = self.remove_env

        add_mounts: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.add_mounts, Unset):
            add_mounts = []
            for add_mounts_item_data in self.add_mounts:
                add_mounts_item = add_mounts_item_data.to_dict()
                add_mounts.append(add_mounts_item)

        allow_sensitive_folders = self.allow_sensitive_folders

        remove_mounts: list[str] | Unset = UNSET
        if not isinstance(self.remove_mounts, Unset):
            remove_mounts = self.remove_mounts

        add_shadows: list[str] | Unset = UNSET
        if not isinstance(self.add_shadows, Unset):
            add_shadows = self.add_shadows

        remove_shadows: list[str] | Unset = UNSET
        if not isinstance(self.remove_shadows, Unset):
            remove_shadows = self.remove_shadows

        restart_policy: str | Unset = UNSET
        if not isinstance(self.restart_policy, Unset):
            restart_policy = self.restart_policy.value

        idle_timeout_seconds = self.idle_timeout_seconds

        auto_remove = self.auto_remove

        labels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        remove_labels: list[str] | Unset = UNSET
        if not isinstance(self.remove_labels, Unset):
            remove_labels = self.remove_labels

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if resources is not UNSET:
            field_dict["resources"] = resources
        if env is not UNSET:
            field_dict["env"] = env
        if remove_env is not UNSET:
            field_dict["remove_env"] = remove_env
        if add_mounts is not UNSET:
            field_dict["add_mounts"] = add_mounts
        if allow_sensitive_folders is not UNSET:
            field_dict["allow_sensitive_folders"] = allow_sensitive_folders
        if remove_mounts is not UNSET:
            field_dict["remove_mounts"] = remove_mounts
        if add_shadows is not UNSET:
            field_dict["add_shadows"] = add_shadows
        if remove_shadows is not UNSET:
            field_dict["remove_shadows"] = remove_shadows
        if restart_policy is not UNSET:
            field_dict["restart_policy"] = restart_policy
        if idle_timeout_seconds is not UNSET:
            field_dict["idle_timeout_seconds"] = idle_timeout_seconds
        if auto_remove is not UNSET:
            field_dict["auto_remove"] = auto_remove
        if labels is not UNSET:
            field_dict["labels"] = labels
        if remove_labels is not UNSET:
            field_dict["remove_labels"] = remove_labels

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mount import Mount  # noqa: PLC0415
        from ..models.resources import Resources  # noqa: PLC0415
        from ..models.sandbox_update_env import SandboxUpdateEnv  # noqa: PLC0415
        from ..models.sandbox_update_labels import SandboxUpdateLabels  # noqa: PLC0415

        d = dict(src_dict)
        _resources = d.pop("resources", UNSET)
        resources: Resources | Unset
        if isinstance(_resources, Unset):
            resources = UNSET
        else:
            resources = Resources.from_dict(_resources)

        _env = d.pop("env", UNSET)
        env: SandboxUpdateEnv | Unset
        if isinstance(_env, Unset):
            env = UNSET
        else:
            env = SandboxUpdateEnv.from_dict(_env)

        remove_env = cast(list[str], d.pop("remove_env", UNSET))

        _add_mounts = d.pop("add_mounts", UNSET)
        add_mounts: list[Mount] | Unset = UNSET
        if _add_mounts is not UNSET:
            add_mounts = []
            for add_mounts_item_data in _add_mounts:
                add_mounts_item = Mount.from_dict(add_mounts_item_data)

                add_mounts.append(add_mounts_item)

        allow_sensitive_folders = d.pop("allow_sensitive_folders", UNSET)

        remove_mounts = cast(list[str], d.pop("remove_mounts", UNSET))

        add_shadows = cast(list[str], d.pop("add_shadows", UNSET))

        remove_shadows = cast(list[str], d.pop("remove_shadows", UNSET))

        _restart_policy = d.pop("restart_policy", UNSET)
        restart_policy: RestartPolicy | Unset
        if isinstance(_restart_policy, Unset):
            restart_policy = UNSET
        else:
            restart_policy = RestartPolicy(_restart_policy)

        idle_timeout_seconds = d.pop("idle_timeout_seconds", UNSET)

        auto_remove = d.pop("auto_remove", UNSET)

        _labels = d.pop("labels", UNSET)
        labels: SandboxUpdateLabels | Unset
        if isinstance(_labels, Unset):
            labels = UNSET
        else:
            labels = SandboxUpdateLabels.from_dict(_labels)

        remove_labels = cast(list[str], d.pop("remove_labels", UNSET))

        sandbox_update = cls(
            resources=resources,
            env=env,
            remove_env=remove_env,
            add_mounts=add_mounts,
            allow_sensitive_folders=allow_sensitive_folders,
            remove_mounts=remove_mounts,
            add_shadows=add_shadows,
            remove_shadows=remove_shadows,
            restart_policy=restart_policy,
            idle_timeout_seconds=idle_timeout_seconds,
            auto_remove=auto_remove,
            labels=labels,
            remove_labels=remove_labels,
        )

        sandbox_update.additional_properties = d
        return sandbox_update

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
