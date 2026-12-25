from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sandbox_usage import SandboxUsage
    from ..models.template import Template
    from ..models.volume_usage import VolumeUsage


T = TypeVar("T", bound="DiskUsage")


@_attrs_define
class DiskUsage:
    """
    Attributes:
        templates_bytes (int):
        sandboxes (list[SandboxUsage]):
        total_bytes (int):
        mirror_bytes (int | Unset): The size of the cache of the registry mirror. `total_bytes` includes it.
        package_cache_bytes (int | Unset): The size of the package caches. `total_bytes` includes it.
        task_bytes (int | Unset): The size of the logs and the results of the tasks. `total_bytes`
            includes it. The sandboxes of the tasks are in `sandboxes`.
        build_cache_bytes (int | Unset): The size of the builder sandboxes, which keep the build cache.
            They are not in `sandboxes`. `total_bytes` includes it.
        templates (list[Template] | Unset): The templates, as in `GET /v1/templates`. `templates_bytes` also
            includes the downloaded layers and the kits.
        leftover_bytes (int | Unset): The files in the template store that no template uses, for example
            from a pull that stopped. `templates_bytes` includes them.
            `POST /v1/templates/prune` removes them. Not set while a pull
            runs, because the files can be of that pull.
        volumes (list[VolumeUsage] | Unset): The volumes of kits. `total_bytes` includes them.
    """

    templates_bytes: int
    sandboxes: list[SandboxUsage]
    total_bytes: int
    mirror_bytes: int | Unset = UNSET
    package_cache_bytes: int | Unset = UNSET
    task_bytes: int | Unset = UNSET
    build_cache_bytes: int | Unset = UNSET
    templates: list[Template] | Unset = UNSET
    leftover_bytes: int | Unset = UNSET
    volumes: list[VolumeUsage] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        templates_bytes = self.templates_bytes

        sandboxes = []
        for sandboxes_item_data in self.sandboxes:
            sandboxes_item = sandboxes_item_data.to_dict()
            sandboxes.append(sandboxes_item)

        total_bytes = self.total_bytes

        mirror_bytes = self.mirror_bytes

        package_cache_bytes = self.package_cache_bytes

        task_bytes = self.task_bytes

        build_cache_bytes = self.build_cache_bytes

        templates: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.templates, Unset):
            templates = []
            for templates_item_data in self.templates:
                templates_item = templates_item_data.to_dict()
                templates.append(templates_item)

        leftover_bytes = self.leftover_bytes

        volumes: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.volumes, Unset):
            volumes = []
            for volumes_item_data in self.volumes:
                volumes_item = volumes_item_data.to_dict()
                volumes.append(volumes_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "templates_bytes": templates_bytes,
                "sandboxes": sandboxes,
                "total_bytes": total_bytes,
            }
        )
        if mirror_bytes is not UNSET:
            field_dict["mirror_bytes"] = mirror_bytes
        if package_cache_bytes is not UNSET:
            field_dict["package_cache_bytes"] = package_cache_bytes
        if task_bytes is not UNSET:
            field_dict["task_bytes"] = task_bytes
        if build_cache_bytes is not UNSET:
            field_dict["build_cache_bytes"] = build_cache_bytes
        if templates is not UNSET:
            field_dict["templates"] = templates
        if leftover_bytes is not UNSET:
            field_dict["leftover_bytes"] = leftover_bytes
        if volumes is not UNSET:
            field_dict["volumes"] = volumes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_usage import SandboxUsage  # noqa: PLC0415
        from ..models.template import Template  # noqa: PLC0415
        from ..models.volume_usage import VolumeUsage  # noqa: PLC0415

        d = dict(src_dict)
        templates_bytes = d.pop("templates_bytes")

        sandboxes = []
        _sandboxes = d.pop("sandboxes")
        for sandboxes_item_data in _sandboxes:
            sandboxes_item = SandboxUsage.from_dict(sandboxes_item_data)

            sandboxes.append(sandboxes_item)

        total_bytes = d.pop("total_bytes")

        mirror_bytes = d.pop("mirror_bytes", UNSET)

        package_cache_bytes = d.pop("package_cache_bytes", UNSET)

        task_bytes = d.pop("task_bytes", UNSET)

        build_cache_bytes = d.pop("build_cache_bytes", UNSET)

        _templates = d.pop("templates", UNSET)
        templates: list[Template] | Unset = UNSET
        if _templates is not UNSET:
            templates = []
            for templates_item_data in _templates:
                templates_item = Template.from_dict(templates_item_data)

                templates.append(templates_item)

        leftover_bytes = d.pop("leftover_bytes", UNSET)

        _volumes = d.pop("volumes", UNSET)
        volumes: list[VolumeUsage] | Unset = UNSET
        if _volumes is not UNSET:
            volumes = []
            for volumes_item_data in _volumes:
                volumes_item = VolumeUsage.from_dict(volumes_item_data)

                volumes.append(volumes_item)

        disk_usage = cls(
            templates_bytes=templates_bytes,
            sandboxes=sandboxes,
            total_bytes=total_bytes,
            mirror_bytes=mirror_bytes,
            package_cache_bytes=package_cache_bytes,
            task_bytes=task_bytes,
            build_cache_bytes=build_cache_bytes,
            templates=templates,
            leftover_bytes=leftover_bytes,
            volumes=volumes,
        )

        disk_usage.additional_properties = d
        return disk_usage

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
