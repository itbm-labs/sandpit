from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.kit_ref_args_args import KitRefArgsArgs


T = TypeVar("T", bound="KitRefArgs")


@_attrs_define
class KitRefArgs:
    """A kit reference and the build arguments of the kit.

    Attributes:
        ref (str): A registry reference, for example `docker.io/acme/kit:1`, or `oci-layout:PATH[:TAG]` on the daemon
            host.
        args (KitRefArgsArgs | Unset): The arguments of the kit, as names and values.
    """

    ref: str
    args: KitRefArgsArgs | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        ref = self.ref

        args: dict[str, Any] | Unset = UNSET
        if not isinstance(self.args, Unset):
            args = self.args.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "ref": ref,
            }
        )
        if args is not UNSET:
            field_dict["args"] = args

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.kit_ref_args_args import KitRefArgsArgs  # noqa: PLC0415

        d = dict(src_dict)
        ref = d.pop("ref")

        _args = d.pop("args", UNSET)
        args: KitRefArgsArgs | Unset
        if isinstance(_args, Unset):
            args = UNSET
        else:
            args = KitRefArgsArgs.from_dict(_args)

        kit_ref_args = cls(
            ref=ref,
            args=args,
        )

        kit_ref_args.additional_properties = d
        return kit_ref_args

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
