from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BuilderCreate")


@_attrs_define
class BuilderCreate:
    """Makes the sandbox a builder sandbox for one build of an image. The
    client has a lease on it. When the client does not renew the lease in
    time (`renewLease`), the daemon ends the build. End the lease with
    `releaseBuilder`.

        Attributes:
            lease_id (str): The ID of the lease. Make it from random bytes, and keep it private.
            lease_seconds (int): How long the builder stays with no `renewLease`.
            cache (str | Unset): The key of the build cache. The builders with the same key,
                template and backend share one cache, and a build can change it
                for the next build. So use one key for each project. While a
                build uses the cache, another build gets a builder with no cache.
                With no key, the builder goes at the end of the build.
            local_images (bool | Unset): Let the registry mirror give the builder the images of the
                templates on the host. A build that starts from a template then
                downloads nothing.
                 Default: False.
    """

    lease_id: str
    lease_seconds: int
    cache: str | Unset = UNSET
    local_images: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        lease_id = self.lease_id

        lease_seconds = self.lease_seconds

        cache = self.cache

        local_images = self.local_images

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "lease_id": lease_id,
                "lease_seconds": lease_seconds,
            }
        )
        if cache is not UNSET:
            field_dict["cache"] = cache
        if local_images is not UNSET:
            field_dict["local_images"] = local_images

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        lease_id = d.pop("lease_id")

        lease_seconds = d.pop("lease_seconds")

        cache = d.pop("cache", UNSET)

        local_images = d.pop("local_images", UNSET)

        builder_create = cls(
            lease_id=lease_id,
            lease_seconds=lease_seconds,
            cache=cache,
            local_images=local_images,
        )

        builder_create.additional_properties = d
        return builder_create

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
