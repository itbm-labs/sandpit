from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.package_cache_name import PackageCacheName
from ..models.package_cache_scope import PackageCacheScope
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.sandbox_caches_skipped_item import SandboxCachesSkippedItem


T = TypeVar("T", bound="SandboxCaches")


@_attrs_define
class SandboxCaches:
    """The package caches of a sandbox. Not set for none.

    Attributes:
        names (list[PackageCacheName]):
        scope (PackageCacheScope): The sandboxes that share a package cache. `project` (the default):
            the sandboxes of the same workspace folder or of the same Git
            repository with its worktrees. `all`: each sandbox with this scope.
        project (str | Unset): The host folder of the project. Only in the scope `project`.
        skipped (list[SandboxCachesSkippedItem] | Unset): The caches that the last start did not give to the sandbox.
            `warnings` has the same information as text.
    """

    names: list[PackageCacheName]
    scope: PackageCacheScope
    project: str | Unset = UNSET
    skipped: list[SandboxCachesSkippedItem] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        names = []
        for names_item_data in self.names:
            names_item = names_item_data.value
            names.append(names_item)

        scope = self.scope.value

        project = self.project

        skipped: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.skipped, Unset):
            skipped = []
            for skipped_item_data in self.skipped:
                skipped_item = skipped_item_data.to_dict()
                skipped.append(skipped_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "names": names,
                "scope": scope,
            }
        )
        if project is not UNSET:
            field_dict["project"] = project
        if skipped is not UNSET:
            field_dict["skipped"] = skipped

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_caches_skipped_item import SandboxCachesSkippedItem  # noqa: PLC0415

        d = dict(src_dict)
        names = []
        _names = d.pop("names")
        for names_item_data in _names:
            names_item = PackageCacheName(names_item_data)

            names.append(names_item)

        scope = PackageCacheScope(d.pop("scope"))

        project = d.pop("project", UNSET)

        _skipped = d.pop("skipped", UNSET)
        skipped: list[SandboxCachesSkippedItem] | Unset = UNSET
        if _skipped is not UNSET:
            skipped = []
            for skipped_item_data in _skipped:
                skipped_item = SandboxCachesSkippedItem.from_dict(skipped_item_data)

                skipped.append(skipped_item)

        sandbox_caches = cls(
            names=names,
            scope=scope,
            project=project,
            skipped=skipped,
        )

        sandbox_caches.additional_properties = d
        return sandbox_caches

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
