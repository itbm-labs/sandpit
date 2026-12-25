from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_status_state import SecretStatusState
from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretStatus")


@_attrs_define
class SecretStatus:
    """What the daemon knows about the value of a secret. It is not set when
    the daemon knows nothing. The daemon keeps it in memory only.

        Attributes:
            state (SecretStatusState): `ok`: the credential helper gave the value, or a server accepted
                it in a check. `rejected`: a server refused the value, for example
                with HTTP 401. `helper_failed`: the credential helper did not give
                the value, so requests to the hosts of the secret fail.
            message (str):
            hint (str | Unset): What the user can do.
            time (datetime.datetime | Unset):
            host (str | Unset): The host that refused the value. The name can come from a sandbox.
            sandbox (str | Unset): The sandbox that sent the refused request.
            http_status (int | Unset):
    """

    state: SecretStatusState
    message: str
    hint: str | Unset = UNSET
    time: datetime.datetime | Unset = UNSET
    host: str | Unset = UNSET
    sandbox: str | Unset = UNSET
    http_status: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        state = self.state.value

        message = self.message

        hint = self.hint

        time: str | Unset = UNSET
        if not isinstance(self.time, Unset):
            time = self.time.isoformat()

        host = self.host

        sandbox = self.sandbox

        http_status = self.http_status

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "state": state,
                "message": message,
            }
        )
        if hint is not UNSET:
            field_dict["hint"] = hint
        if time is not UNSET:
            field_dict["time"] = time
        if host is not UNSET:
            field_dict["host"] = host
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if http_status is not UNSET:
            field_dict["http_status"] = http_status

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        state = SecretStatusState(d.pop("state"))

        message = d.pop("message")

        hint = d.pop("hint", UNSET)

        _time = d.pop("time", UNSET)
        time: datetime.datetime | Unset
        if isinstance(_time, Unset):
            time = UNSET
        else:
            time = datetime.datetime.fromisoformat(_time)

        host = d.pop("host", UNSET)

        sandbox = d.pop("sandbox", UNSET)

        http_status = d.pop("http_status", UNSET)

        secret_status = cls(
            state=state,
            message=message,
            hint=hint,
            time=time,
            host=host,
            sandbox=sandbox,
            http_status=http_status,
        )

        secret_status.additional_properties = d
        return secret_status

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
