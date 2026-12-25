from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxBuilder")


@_attrs_define
class SandboxBuilder:
    """Set only for a builder sandbox, which builds images and can keep the build cache.

    Attributes:
        in_use (bool): True while a build uses the builder.
        cache (str | Unset): The key of the build cache. Not set for a builder with no cache.
        cache_limit_bytes (int | Unset): The size limit of the build cache of the host
            (`templates.build_cache_size`). At the end of a build, make the
            cache in the builder smaller than this value: the daemon can only
            remove a complete builder. Not set for a builder with no cache.
        used_at (datetime.datetime | Unset): The end of the last build, or the start of the first one.
    """

    in_use: bool
    cache: str | Unset = UNSET
    cache_limit_bytes: int | Unset = UNSET
    used_at: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        in_use = self.in_use

        cache = self.cache

        cache_limit_bytes = self.cache_limit_bytes

        used_at: str | Unset = UNSET
        if not isinstance(self.used_at, Unset):
            used_at = self.used_at.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "in_use": in_use,
            }
        )
        if cache is not UNSET:
            field_dict["cache"] = cache
        if cache_limit_bytes is not UNSET:
            field_dict["cache_limit_bytes"] = cache_limit_bytes
        if used_at is not UNSET:
            field_dict["used_at"] = used_at

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        in_use = d.pop("in_use")

        cache = d.pop("cache", UNSET)

        cache_limit_bytes = d.pop("cache_limit_bytes", UNSET)

        _used_at = d.pop("used_at", UNSET)
        used_at: datetime.datetime | Unset
        if isinstance(_used_at, Unset):
            used_at = UNSET
        else:
            used_at = datetime.datetime.fromisoformat(_used_at)

        sandbox_builder = cls(
            in_use=in_use,
            cache=cache,
            cache_limit_bytes=cache_limit_bytes,
            used_at=used_at,
        )

        sandbox_builder.additional_properties = d
        return sandbox_builder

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
