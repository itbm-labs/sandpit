from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="BrowserApproval")


@_attrs_define
class BrowserApproval:
    """A URL that a program in the sandbox wants to open in the browser of
    the host. The URL comes from the guest, so it is untrusted. Show it
    only as escaped text.

        Attributes:
            url (str): The URL that the daemon opens after an allow.
            host (str):
            path (str):
            login (bool): True when the URL is on the login page of a known OAuth provider.
    """

    url: str
    host: str
    path: str
    login: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        url = self.url

        host = self.host

        path = self.path

        login = self.login

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "url": url,
                "host": host,
                "path": path,
                "login": login,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        url = d.pop("url")

        host = d.pop("host")

        path = d.pop("path")

        login = d.pop("login")

        browser_approval = cls(
            url=url,
            host=host,
            path=path,
            login=login,
        )

        browser_approval.additional_properties = d
        return browser_approval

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
