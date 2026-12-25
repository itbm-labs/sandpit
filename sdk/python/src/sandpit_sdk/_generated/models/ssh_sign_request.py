from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SSHSignRequest")


@_attrs_define
class SSHSignRequest:
    """A signature request through the forwarded SSH agent. The daemon reads
    `purpose`, `user`, `namespace` and `server_host_key` from the data to
    sign. That data comes from the guest, so these fields are untrusted.

        Attributes:
            key_fingerprint (str | Unset): The SHA-256 fingerprint of the key, for example `SHA256:...`.
            key_type (str | Unset): The key type, for example `ssh-ed25519`.
            key_comment (str | Unset): The comment of the key in the host agent.
            purpose (str | Unset): What the signature is for: SSH user authentication, an SSHSIG signature (for example a
                Git commit), or unknown.
            user (str | Unset): The user name of an SSH user authentication.
            namespace (str | Unset): The namespace of an SSHSIG signature, for example `git`.
            server_host_key (str | Unset): The fingerprint of the server host key, as the guest reports it.
    """

    key_fingerprint: str | Unset = UNSET
    key_type: str | Unset = UNSET
    key_comment: str | Unset = UNSET
    purpose: str | Unset = UNSET
    user: str | Unset = UNSET
    namespace: str | Unset = UNSET
    server_host_key: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        key_fingerprint = self.key_fingerprint

        key_type = self.key_type

        key_comment = self.key_comment

        purpose = self.purpose

        user = self.user

        namespace = self.namespace

        server_host_key = self.server_host_key

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if key_fingerprint is not UNSET:
            field_dict["key_fingerprint"] = key_fingerprint
        if key_type is not UNSET:
            field_dict["key_type"] = key_type
        if key_comment is not UNSET:
            field_dict["key_comment"] = key_comment
        if purpose is not UNSET:
            field_dict["purpose"] = purpose
        if user is not UNSET:
            field_dict["user"] = user
        if namespace is not UNSET:
            field_dict["namespace"] = namespace
        if server_host_key is not UNSET:
            field_dict["server_host_key"] = server_host_key

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        key_fingerprint = d.pop("key_fingerprint", UNSET)

        key_type = d.pop("key_type", UNSET)

        key_comment = d.pop("key_comment", UNSET)

        purpose = d.pop("purpose", UNSET)

        user = d.pop("user", UNSET)

        namespace = d.pop("namespace", UNSET)

        server_host_key = d.pop("server_host_key", UNSET)

        ssh_sign_request = cls(
            key_fingerprint=key_fingerprint,
            key_type=key_type,
            key_comment=key_comment,
            purpose=purpose,
            user=user,
            namespace=namespace,
            server_host_key=server_host_key,
        )

        ssh_sign_request.additional_properties = d
        return ssh_sign_request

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
