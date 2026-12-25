from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.event_sink_credential_headers import EventSinkCredentialHeaders


T = TypeVar("T", bound="EventSinkCredential")


@_attrs_define
class EventSinkCredential:
    """
    Attributes:
        headers (EventSinkCredentialHeaders): Header names and their secret values, for example `Authorization`. The
            daemon keeps them in the keychain.
    """

    headers: EventSinkCredentialHeaders
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        headers = self.headers.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "headers": headers,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.event_sink_credential_headers import EventSinkCredentialHeaders  # noqa: PLC0415

        d = dict(src_dict)
        headers = EventSinkCredentialHeaders.from_dict(d.pop("headers"))

        event_sink_credential = cls(
            headers=headers,
        )

        event_sink_credential.additional_properties = d
        return event_sink_credential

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
