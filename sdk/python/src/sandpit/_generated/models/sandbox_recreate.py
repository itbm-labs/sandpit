from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_options import KitOptions
    from ..models.kit_ref_args import KitRefArgs


T = TypeVar("T", bound="SandboxRecreate")


@_attrs_define
class SandboxRecreate:
    """
    Attributes:
        kits (list[KitRefArgs] | Unset): New kit references. The default is the kits of the sandbox.
        reject_capabilities (list[str] | Unset):
        kit_options (KitOptions | Unset): Host values for some kit capabilities. Each host path needs the
            scope `admin`: `ssh_agent_socket`, `ssh_known_hosts`,
            `git_identity_config`, `docker_auth_config` and
            `skills_host_store`.
    """

    kits: list[KitRefArgs] | Unset = UNSET
    reject_capabilities: list[str] | Unset = UNSET
    kit_options: KitOptions | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kits: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.kits, Unset):
            kits = []
            for kits_item_data in self.kits:
                kits_item = kits_item_data.to_dict()
                kits.append(kits_item)

        reject_capabilities: list[str] | Unset = UNSET
        if not isinstance(self.reject_capabilities, Unset):
            reject_capabilities = self.reject_capabilities

        kit_options: dict[str, Any] | Unset = UNSET
        if not isinstance(self.kit_options, Unset):
            kit_options = self.kit_options.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if kits is not UNSET:
            field_dict["kits"] = kits
        if reject_capabilities is not UNSET:
            field_dict["reject_capabilities"] = reject_capabilities
        if kit_options is not UNSET:
            field_dict["kit_options"] = kit_options

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_options import KitOptions  # noqa: PLC0415
        from ..models.kit_ref_args import KitRefArgs  # noqa: PLC0415

        d = dict(src_dict)
        _kits = d.pop("kits", UNSET)
        kits: list[KitRefArgs] | Unset = UNSET
        if _kits is not UNSET:
            kits = []
            for kits_item_data in _kits:
                kits_item = KitRefArgs.from_dict(kits_item_data)

                kits.append(kits_item)

        reject_capabilities = cast(list[str], d.pop("reject_capabilities", UNSET))

        _kit_options = d.pop("kit_options", UNSET)
        kit_options: KitOptions | Unset
        if isinstance(_kit_options, Unset):
            kit_options = UNSET
        else:
            kit_options = KitOptions.from_dict(_kit_options)

        sandbox_recreate = cls(
            kits=kits,
            reject_capabilities=reject_capabilities,
            kit_options=kit_options,
        )

        sandbox_recreate.additional_properties = d
        return sandbox_recreate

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
