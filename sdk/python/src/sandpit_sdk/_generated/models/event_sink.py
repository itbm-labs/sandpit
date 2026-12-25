from __future__ import annotations

import builtins
import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.event_sink_format import EventSinkFormat
from ..models.event_sink_protocol import EventSinkProtocol
from ..models.event_sink_state import EventSinkState
from ..models.event_sink_type import EventSinkType
from ..types import UNSET, Unset

T = TypeVar("T", bound="EventSink")


@_attrs_define
class EventSink:
    """An event sink of the settings or of the organisation policy. No field has a credential.

    Attributes:
        name (str):
        type_ (EventSinkType): `jsonl`: a JSON lines file. `syslog`: RFC 5424 syslog. `otlp`: OpenTelemetry logs.
            `http`: JSON to an HTTP endpoint.
        format_ (EventSinkFormat): `sandpit`: the events of `GET /v1/events`. `ocsf`: OCSF 1.10.0 records.
        state (EventSinkState):
        locked (bool): True for a sink of the organisation policy.
        protocol (EventSinkProtocol | Unset): The protocol of an `otlp` sink.
        types (list[str] | Unset): The event types that the sink gets. Empty means all types.
        delivered (int | Unset):
        dropped (int | Unset): Events that the sink lost because its queue was full.
        failed (int | Unset):
        queued (int | Unset):
        last_error (str | Unset):
        last_success (datetime.datetime | Unset):
    """

    name: str
    type_: EventSinkType
    format_: EventSinkFormat
    state: EventSinkState
    locked: bool
    protocol: EventSinkProtocol | Unset = UNSET
    types: list[str] | Unset = UNSET
    delivered: int | Unset = UNSET
    dropped: int | Unset = UNSET
    failed: int | Unset = UNSET
    queued: int | Unset = UNSET
    last_error: str | Unset = UNSET
    last_success: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> EventSinkType:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    @property
    def format(self) -> EventSinkFormat:
        """The JSON name of the field format_ (read-only)."""
        return self.format_

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        type_ = self.type_.value

        format_ = self.format_.value

        state = self.state.value

        locked = self.locked

        protocol: str | Unset = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value

        types: list[str] | Unset = UNSET
        if not isinstance(self.types, Unset):
            types = self.types

        delivered = self.delivered

        dropped = self.dropped

        failed = self.failed

        queued = self.queued

        last_error = self.last_error

        last_success: str | Unset = UNSET
        if not isinstance(self.last_success, Unset):
            last_success = self.last_success.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "type": type_,
                "format": format_,
                "state": state,
                "locked": locked,
            }
        )
        if protocol is not UNSET:
            field_dict["protocol"] = protocol
        if types is not UNSET:
            field_dict["types"] = types
        if delivered is not UNSET:
            field_dict["delivered"] = delivered
        if dropped is not UNSET:
            field_dict["dropped"] = dropped
        if failed is not UNSET:
            field_dict["failed"] = failed
        if queued is not UNSET:
            field_dict["queued"] = queued
        if last_error is not UNSET:
            field_dict["last_error"] = last_error
        if last_success is not UNSET:
            field_dict["last_success"] = last_success

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        type_ = EventSinkType(d.pop("type"))

        format_ = EventSinkFormat(d.pop("format"))

        state = EventSinkState(d.pop("state"))

        locked = d.pop("locked")

        _protocol = d.pop("protocol", UNSET)
        protocol: EventSinkProtocol | Unset
        if isinstance(_protocol, Unset):
            protocol = UNSET
        else:
            protocol = EventSinkProtocol(_protocol)

        types = cast(list[str], d.pop("types", UNSET))

        delivered = d.pop("delivered", UNSET)

        dropped = d.pop("dropped", UNSET)

        failed = d.pop("failed", UNSET)

        queued = d.pop("queued", UNSET)

        last_error = d.pop("last_error", UNSET)

        _last_success = d.pop("last_success", UNSET)
        last_success: datetime.datetime | Unset
        if isinstance(_last_success, Unset):
            last_success = UNSET
        else:
            last_success = datetime.datetime.fromisoformat(_last_success)

        event_sink = cls(
            name=name,
            type_=type_,
            format_=format_,
            state=state,
            locked=locked,
            protocol=protocol,
            types=types,
            delivered=delivered,
            dropped=dropped,
            failed=failed,
            queued=queued,
            last_error=last_error,
            last_success=last_success,
        )

        event_sink.additional_properties = d
        return event_sink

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
