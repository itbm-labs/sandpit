from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.remote_ssh_access import RemoteSSHAccess
    from ..models.remote_tls_access import RemoteTLSAccess


T = TypeVar("T", bound="RemoteAccess")


@_attrs_define
class RemoteAccess:
    """
    Attributes:
        ssh (RemoteSSHAccess):
        tls (RemoteTLSAccess):
    """

    ssh: RemoteSSHAccess
    tls: RemoteTLSAccess
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ssh = self.ssh.to_dict()

        tls = self.tls.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ssh": ssh,
                "tls": tls,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.remote_ssh_access import RemoteSSHAccess  # noqa: PLC0415
        from ..models.remote_tls_access import RemoteTLSAccess  # noqa: PLC0415

        d = dict(src_dict)
        ssh = RemoteSSHAccess.from_dict(d.pop("ssh"))

        tls = RemoteTLSAccess.from_dict(d.pop("tls"))

        remote_access = cls(
            ssh=ssh,
            tls=tls,
        )

        remote_access.additional_properties = d
        return remote_access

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
