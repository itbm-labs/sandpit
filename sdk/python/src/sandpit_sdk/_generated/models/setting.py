from __future__ import annotations

import builtins
from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.setting_source import SettingSource
from ..types import UNSET, Unset

T = TypeVar("T", bound="Setting")


@_attrs_define
class Setting:
    """One key of the settings file, or one entry of a map such as `agents.claude`.

    Attributes:
        key (str): The name with its parents, for example `approvals.timeout`.
        type_ (str): The type of the value: `true or false`, `number`, `size`, `duration`, `text`, `rate limit`, `list`,
            `list of entries` or `map`. A later version can add types.
        value (Any): The value in use, as JSON. Null for an entry that a map does not have.
        text (str): The value as text. A list has one item on each line. A map and a
            list of entries are YAML.
        summary (str): The value on one line. For a list of entries, only the names.
        default (Any): The default value, as JSON. Null for an entry of a map.
        default_summary (str): The default value on one line.
        source (SettingSource): Where the value comes from. `organisation`: the organisation
            policy does not permit the value of the file or the default.
            `environment`: a variable of the daemon, for example
            `HTTPS_PROXY`. `system`: the settings of the operating system,
            for the proxy.
        applies (str): When a change applies: `at once`, `to new sandboxes`, `at the next start of a sandbox` or `after
            a restart of the daemon`.
        description (str):
        host_only (bool): True when only a client on the computer of the daemon can change the key.
        parent (str | Unset): The key of the map, for an entry of a map. The list has the map and its entries.
        note (str | Unset): More about the value, for example what the organisation policy permits.
    """

    key: str
    type_: str
    value: Any
    text: str
    summary: str
    default: Any
    default_summary: str
    source: SettingSource
    applies: str
    description: str
    host_only: bool
    parent: str | Unset = UNSET
    note: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def type(self) -> str:
        """The JSON name of the field type_ (read-only)."""
        return self.type_

    def to_dict(self) -> dict[str, Any]:
        key = self.key

        type_ = self.type_

        value = self.value

        text = self.text

        summary = self.summary

        default = self.default

        default_summary = self.default_summary

        source = self.source.value

        applies = self.applies

        description = self.description

        host_only = self.host_only

        parent = self.parent

        note = self.note

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "key": key,
                "type": type_,
                "value": value,
                "text": text,
                "summary": summary,
                "default": default,
                "default_summary": default_summary,
                "source": source,
                "applies": applies,
                "description": description,
                "host_only": host_only,
            }
        )
        if parent is not UNSET:
            field_dict["parent"] = parent
        if note is not UNSET:
            field_dict["note"] = note

        return field_dict

    @classmethod
    def from_dict(cls: builtins.type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        key = d.pop("key")

        type_ = d.pop("type")

        value = d.pop("value")

        text = d.pop("text")

        summary = d.pop("summary")

        default = d.pop("default")

        default_summary = d.pop("default_summary")

        source = SettingSource(d.pop("source"))

        applies = d.pop("applies")

        description = d.pop("description")

        host_only = d.pop("host_only")

        parent = d.pop("parent", UNSET)

        note = d.pop("note", UNSET)

        setting = cls(
            key=key,
            type_=type_,
            value=value,
            text=text,
            summary=summary,
            default=default,
            default_summary=default_summary,
            source=source,
            applies=applies,
            description=description,
            host_only=host_only,
            parent=parent,
            note=note,
        )

        setting.additional_properties = d
        return setting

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
