from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.kit_kind import KitKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="Kit")


@_attrs_define
class Kit:
    """A kit image on the host. The display name, the description, the
    author, the source URL and the licences come from the kit, so they
    are untrusted. Show them only as escaped text.

        Attributes:
            id (str):
            ref (str): The reference that the kit was pulled with.
            digest (str):
            kind (KitKind): `workload`: the kit gives the main program of the sandbox. `mixin`: the kit adds capabilities to
                a workload.
            capabilities (list[str]): The capability types that the kit asks for, for example `network-policy@2`.
            size_bytes (int):
            pulled_at (datetime.datetime):
            refs (list[str] | Unset): All references of the kit image on the host.
            signed_by (list[str] | Unset): The fingerprints of the allowed keys that signed the image. Not
                set when no signature rule names the image.
            display_name (str | Unset):
            version (str | Unset):
            description (str | Unset):
            author (str | Unset):
            source_url (str | Unset):
            licenses (list[str] | Unset):
            in_use (bool | Unset): True when a sandbox uses the kit.
    """

    id: str
    ref: str
    digest: str
    kind: KitKind
    capabilities: list[str]
    size_bytes: int
    pulled_at: datetime.datetime
    refs: list[str] | Unset = UNSET
    signed_by: list[str] | Unset = UNSET
    display_name: str | Unset = UNSET
    version: str | Unset = UNSET
    description: str | Unset = UNSET
    author: str | Unset = UNSET
    source_url: str | Unset = UNSET
    licenses: list[str] | Unset = UNSET
    in_use: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        ref = self.ref

        digest = self.digest

        kind = self.kind.value

        capabilities = self.capabilities

        size_bytes = self.size_bytes

        pulled_at = self.pulled_at.isoformat()

        refs: list[str] | Unset = UNSET
        if not isinstance(self.refs, Unset):
            refs = self.refs

        signed_by: list[str] | Unset = UNSET
        if not isinstance(self.signed_by, Unset):
            signed_by = self.signed_by

        display_name = self.display_name

        version = self.version

        description = self.description

        author = self.author

        source_url = self.source_url

        licenses: list[str] | Unset = UNSET
        if not isinstance(self.licenses, Unset):
            licenses = self.licenses

        in_use = self.in_use

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "ref": ref,
                "digest": digest,
                "kind": kind,
                "capabilities": capabilities,
                "size_bytes": size_bytes,
                "pulled_at": pulled_at,
            }
        )
        if refs is not UNSET:
            field_dict["refs"] = refs
        if signed_by is not UNSET:
            field_dict["signed_by"] = signed_by
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if version is not UNSET:
            field_dict["version"] = version
        if description is not UNSET:
            field_dict["description"] = description
        if author is not UNSET:
            field_dict["author"] = author
        if source_url is not UNSET:
            field_dict["source_url"] = source_url
        if licenses is not UNSET:
            field_dict["licenses"] = licenses
        if in_use is not UNSET:
            field_dict["in_use"] = in_use

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        ref = d.pop("ref")

        digest = d.pop("digest")

        kind = KitKind(d.pop("kind"))

        capabilities = cast(list[str], d.pop("capabilities"))

        size_bytes = d.pop("size_bytes")

        pulled_at = datetime.datetime.fromisoformat(d.pop("pulled_at"))

        refs = cast(list[str], d.pop("refs", UNSET))

        signed_by = cast(list[str], d.pop("signed_by", UNSET))

        display_name = d.pop("display_name", UNSET)

        version = d.pop("version", UNSET)

        description = d.pop("description", UNSET)

        author = d.pop("author", UNSET)

        source_url = d.pop("source_url", UNSET)

        licenses = cast(list[str], d.pop("licenses", UNSET))

        in_use = d.pop("in_use", UNSET)

        kit = cls(
            id=id,
            ref=ref,
            digest=digest,
            kind=kind,
            capabilities=capabilities,
            size_bytes=size_bytes,
            pulled_at=pulled_at,
            refs=refs,
            signed_by=signed_by,
            display_name=display_name,
            version=version,
            description=description,
            author=author,
            source_url=source_url,
            licenses=licenses,
            in_use=in_use,
        )

        kit.additional_properties = d
        return kit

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
