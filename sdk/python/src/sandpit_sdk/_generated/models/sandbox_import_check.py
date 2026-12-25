from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sandbox_bundle_manifest import SandboxBundleManifest


T = TypeVar("T", bound="SandboxImportCheck")


@_attrs_define
class SandboxImportCheck:
    """
    Attributes:
        manifest (SandboxBundleManifest): The first member of a move bundle (`sandpit-move.json`, at most
            1 MiB). It has the names of the secrets, never their values.
        name (str | Unset): The name of the new sandbox.
        workspace (str | Unset): The absolute path of the workspace on this host.
        drop_mounts (bool | Unset):  Default: False.
        allow_sensitive_folders (bool | Unset): Accept a workspace or a mount that is the home folder of the user, that
            holds it, or that has keys or logins. The default is false.
        backend (str | Unset):
    """

    manifest: SandboxBundleManifest
    name: str | Unset = UNSET
    workspace: str | Unset = UNSET
    drop_mounts: bool | Unset = False
    allow_sensitive_folders: bool | Unset = UNSET
    backend: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        manifest = self.manifest.to_dict()

        name = self.name

        workspace = self.workspace

        drop_mounts = self.drop_mounts

        allow_sensitive_folders = self.allow_sensitive_folders

        backend = self.backend

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "manifest": manifest,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if workspace is not UNSET:
            field_dict["workspace"] = workspace
        if drop_mounts is not UNSET:
            field_dict["drop_mounts"] = drop_mounts
        if allow_sensitive_folders is not UNSET:
            field_dict["allow_sensitive_folders"] = allow_sensitive_folders
        if backend is not UNSET:
            field_dict["backend"] = backend

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_bundle_manifest import SandboxBundleManifest  # noqa: PLC0415

        d = dict(src_dict)
        manifest = SandboxBundleManifest.from_dict(d.pop("manifest"))

        name = d.pop("name", UNSET)

        workspace = d.pop("workspace", UNSET)

        drop_mounts = d.pop("drop_mounts", UNSET)

        allow_sensitive_folders = d.pop("allow_sensitive_folders", UNSET)

        backend = d.pop("backend", UNSET)

        sandbox_import_check = cls(
            manifest=manifest,
            name=name,
            workspace=workspace,
            drop_mounts=drop_mounts,
            allow_sensitive_folders=allow_sensitive_folders,
            backend=backend,
        )

        sandbox_import_check.additional_properties = d
        return sandbox_import_check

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
