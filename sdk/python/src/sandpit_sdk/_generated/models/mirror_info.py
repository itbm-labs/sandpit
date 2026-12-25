from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="MirrorInfo")


@_attrs_define
class MirrorInfo:
    """The pull-through registry mirror of the daemon.

    Attributes:
        enabled (bool): True when new sandboxes use the mirror (`mirror.enabled`).
        url (str): The address of the mirror in the guest, `http://registry.sandpit.internal:5000`.
        bytes_ (int): The size of the cache.
        max_bytes (int): The size limit of the cache (`mirror.max_size`).
        host_credentials (bool): True when the mirror uses the registry credentials of the host user
            (`mirror.host_credentials`).
    """

    enabled: bool
    url: str
    bytes_: int
    max_bytes: int
    host_credentials: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def bytes(self) -> int:
        """The JSON name of the field bytes_ (read-only)."""
        return self.bytes_

    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        url = self.url

        bytes_ = self.bytes_

        max_bytes = self.max_bytes

        host_credentials = self.host_credentials

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "enabled": enabled,
                "url": url,
                "bytes": bytes_,
                "max_bytes": max_bytes,
                "host_credentials": host_credentials,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled")

        url = d.pop("url")

        bytes_ = d.pop("bytes")

        max_bytes = d.pop("max_bytes")

        host_credentials = d.pop("host_credentials")

        mirror_info = cls(
            enabled=enabled,
            url=url,
            bytes_=bytes_,
            max_bytes=max_bytes,
            host_credentials=host_credentials,
        )

        mirror_info.additional_properties = d
        return mirror_info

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
