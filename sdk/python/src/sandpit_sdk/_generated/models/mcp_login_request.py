from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_login_request_method import McpLoginRequestMethod

T = TypeVar("T", bound="McpLoginRequest")


@_attrs_define
class McpLoginRequest:
    """
    Attributes:
        method (McpLoginRequestMethod): `browser`: the browser of the host goes back to a loopback address of the
            daemon. `manual`: you copy a code from the browser.
    """

    method: McpLoginRequestMethod
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        method = self.method.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "method": method,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        method = McpLoginRequestMethod(d.pop("method"))

        mcp_login_request = cls(
            method=method,
        )

        mcp_login_request.additional_properties = d
        return mcp_login_request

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
