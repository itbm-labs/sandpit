from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.package_cache_name import PackageCacheName
from ..models.package_cache_scope import PackageCacheScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="PackageCache")


@_attrs_define
class PackageCache:
    """
    Attributes:
        id (str): The ID, for example `npm-0123456789abcdef`.
        name (PackageCacheName): A package manager. Only one running sandbox can use a cache of
            `cargo`, `maven` or `gradle` at the same time.
        scope (PackageCacheScope): The sandboxes that share a package cache. `project` (the default):
            the sandboxes of the same workspace folder or of the same Git
            repository with its worktrees. `all`: each sandbox with this scope.
        in_use (bool): A running sandbox uses the cache.
        sandboxes (list[str]): The names of the sandboxes that have the cache.
        created_at (datetime.datetime):
        used_at (datetime.datetime): The time of the last start of a sandbox with the cache.
        project (str | Unset): The host folder of the project. Only in the scope `project`.
        size_bytes (int | Unset): The size of the files. Not set when the daemon cannot find it.
    """

    id: str
    name: PackageCacheName
    scope: PackageCacheScope
    in_use: bool
    sandboxes: list[str]
    created_at: datetime.datetime
    used_at: datetime.datetime
    project: str | Unset = UNSET
    size_bytes: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name.value

        scope = self.scope.value

        in_use = self.in_use

        sandboxes = self.sandboxes

        created_at = self.created_at.isoformat()

        used_at = self.used_at.isoformat()

        project = self.project

        size_bytes = self.size_bytes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "scope": scope,
                "in_use": in_use,
                "sandboxes": sandboxes,
                "created_at": created_at,
                "used_at": used_at,
            }
        )
        if project is not UNSET:
            field_dict["project"] = project
        if size_bytes is not UNSET:
            field_dict["size_bytes"] = size_bytes

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = PackageCacheName(d.pop("name"))

        scope = PackageCacheScope(d.pop("scope"))

        in_use = d.pop("in_use")

        sandboxes = cast(list[str], d.pop("sandboxes"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        used_at = datetime.datetime.fromisoformat(d.pop("used_at"))

        project = d.pop("project", UNSET)

        size_bytes = d.pop("size_bytes", UNSET)

        package_cache = cls(
            id=id,
            name=name,
            scope=scope,
            in_use=in_use,
            sandboxes=sandboxes,
            created_at=created_at,
            used_at=used_at,
            project=project,
            size_bytes=size_bytes,
        )

        package_cache.additional_properties = d
        return package_cache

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
