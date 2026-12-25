from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.secret_verification_result import SecretVerificationResult
from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretVerification")


@_attrs_define
class SecretVerification:
    """
    Attributes:
        result (SecretVerificationResult): `accepted`: the server accepted the value. `refused`: the server
            refused it. `unknown`: the server did not answer, or its answer
            does not tell.
        message (str):
        hint (str | Unset):
        host (str | Unset): The host that the daemon asked.
        http_status (int | Unset):
    """

    result: SecretVerificationResult
    message: str
    hint: str | Unset = UNSET
    host: str | Unset = UNSET
    http_status: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        result = self.result.value

        message = self.message

        hint = self.hint

        host = self.host

        http_status = self.http_status

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "result": result,
                "message": message,
            }
        )
        if hint is not UNSET:
            field_dict["hint"] = hint
        if host is not UNSET:
            field_dict["host"] = host
        if http_status is not UNSET:
            field_dict["http_status"] = http_status

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        result = SecretVerificationResult(d.pop("result"))

        message = d.pop("message")

        hint = d.pop("hint", UNSET)

        host = d.pop("host", UNSET)

        http_status = d.pop("http_status", UNSET)

        secret_verification = cls(
            result=result,
            message=message,
            hint=hint,
            host=host,
            http_status=http_status,
        )

        secret_verification.additional_properties = d
        return secret_verification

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
