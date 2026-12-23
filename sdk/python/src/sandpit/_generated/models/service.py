from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_login_method import SecretLoginMethod
from ..types import UNSET, Unset

T = TypeVar("T", bound="Service")


@_attrs_define
class Service:
    """
    Attributes:
        name (str):
        env (list[str]):
        hosts (list[str]):
        phase (int): The phase of the Sandpit plan that added the service.
        injection (str | Unset):
        available (bool | Unset): True when this version of the daemon supports the service. False when this version
            cannot use the service.
        login_methods (list[SecretLoginMethod] | Unset): The OAuth login methods of the service. Empty when the service
            has no OAuth login.
    """

    name: str
    env: list[str]
    hosts: list[str]
    phase: int
    injection: str | Unset = UNSET
    available: bool | Unset = UNSET
    login_methods: list[SecretLoginMethod] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        env = self.env

        hosts = self.hosts

        phase = self.phase

        injection = self.injection

        available = self.available

        login_methods: list[str] | Unset = UNSET
        if not isinstance(self.login_methods, Unset):
            login_methods = []
            for login_methods_item_data in self.login_methods:
                login_methods_item = login_methods_item_data.value
                login_methods.append(login_methods_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "env": env,
                "hosts": hosts,
                "phase": phase,
            }
        )
        if injection is not UNSET:
            field_dict["injection"] = injection
        if available is not UNSET:
            field_dict["available"] = available
        if login_methods is not UNSET:
            field_dict["login_methods"] = login_methods

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        env = cast(list[str], d.pop("env"))

        hosts = cast(list[str], d.pop("hosts"))

        phase = d.pop("phase")

        injection = d.pop("injection", UNSET)

        available = d.pop("available", UNSET)

        _login_methods = d.pop("login_methods", UNSET)
        login_methods: list[SecretLoginMethod] | Unset = UNSET
        if _login_methods is not UNSET:
            login_methods = []
            for login_methods_item_data in _login_methods:
                login_methods_item = SecretLoginMethod(login_methods_item_data)

                login_methods.append(login_methods_item)

        service = cls(
            name=name,
            env=env,
            hosts=hosts,
            phase=phase,
            injection=injection,
            available=available,
            login_methods=login_methods,
        )

        service.additional_properties = d
        return service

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
