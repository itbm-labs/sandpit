from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PolicyCheckRequest")


@_attrs_define
class PolicyCheckRequest:
    """
    Attributes:
        sandbox (str | Unset):
        url (str | Unset): A URL, for example `https://api.github.com/user`. Sets host, port, method and path.
        host (str | Unset): Host name or IP address.
        port (int | Unset):
        method (str | Unset):
        path (str | Unset):
    """

    sandbox: str | Unset = UNSET
    url: str | Unset = UNSET
    host: str | Unset = UNSET
    port: int | Unset = UNSET
    method: str | Unset = UNSET
    path: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sandbox = self.sandbox

        url = self.url

        host = self.host

        port = self.port

        method = self.method

        path = self.path

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if url is not UNSET:
            field_dict["url"] = url
        if host is not UNSET:
            field_dict["host"] = host
        if port is not UNSET:
            field_dict["port"] = port
        if method is not UNSET:
            field_dict["method"] = method
        if path is not UNSET:
            field_dict["path"] = path

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        sandbox = d.pop("sandbox", UNSET)

        url = d.pop("url", UNSET)

        host = d.pop("host", UNSET)

        port = d.pop("port", UNSET)

        method = d.pop("method", UNSET)

        path = d.pop("path", UNSET)

        policy_check_request = cls(
            sandbox=sandbox,
            url=url,
            host=host,
            port=port,
            method=method,
            path=path,
        )

        policy_check_request.additional_properties = d
        return policy_check_request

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
