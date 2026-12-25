from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.policy_group_download import PolicyGroupDownload


T = TypeVar("T", bound="PolicyGroup")


@_attrs_define
class PolicyGroup:
    """A named list of the hosts of a common tool.

    Attributes:
        name (str):
        description (str):
        docs (str): The web page that names the hosts.
        hosts (list[str]): The host patterns of the group. The group allows all traffic to them.
        note (str | Unset): A warning for the user, for example that a host takes uploads.
        downloads (list[PolicyGroupDownload] | Unset): The hosts of which the group allows only some downloads.
    """

    name: str
    description: str
    docs: str
    hosts: list[str]
    note: str | Unset = UNSET
    downloads: list[PolicyGroupDownload] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        description = self.description

        docs = self.docs

        hosts = self.hosts

        note = self.note

        downloads: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.downloads, Unset):
            downloads = []
            for downloads_item_data in self.downloads:
                downloads_item = downloads_item_data.to_dict()
                downloads.append(downloads_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "description": description,
                "docs": docs,
                "hosts": hosts,
            }
        )
        if note is not UNSET:
            field_dict["note"] = note
        if downloads is not UNSET:
            field_dict["downloads"] = downloads

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.policy_group_download import PolicyGroupDownload  # noqa: PLC0415

        d = dict(src_dict)
        name = d.pop("name")

        description = d.pop("description")

        docs = d.pop("docs")

        hosts = cast(list[str], d.pop("hosts"))

        note = d.pop("note", UNSET)

        _downloads = d.pop("downloads", UNSET)
        downloads: list[PolicyGroupDownload] | Unset = UNSET
        if _downloads is not UNSET:
            downloads = []
            for downloads_item_data in _downloads:
                downloads_item = PolicyGroupDownload.from_dict(downloads_item_data)

                downloads.append(downloads_item)

        policy_group = cls(
            name=name,
            description=description,
            docs=docs,
            hosts=hosts,
            note=note,
            downloads=downloads,
        )

        policy_group.additional_properties = d
        return policy_group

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
