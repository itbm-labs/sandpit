from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.guard_alert import GuardAlert


T = TypeVar("T", bound="GuardChange")


@_attrs_define
class GuardChange:
    """
    Attributes:
        alert (GuardAlert): An alert of a workspace guard. The names of files come from the
            sandbox, so they are untrusted. No field has a value of the Git
            config.
        diff (str): The change as a unified diff, cut at about 256 KiB. For a file
            that is still there, it is the change since the start of the
            session. For a file or a value that Sandpit removed, it has the
            removed text as new lines. It can have secrets of the Git config.
            Empty when Sandpit has no text.
    """

    alert: GuardAlert
    diff: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        alert = self.alert.to_dict()

        diff = self.diff

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "alert": alert,
                "diff": diff,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.guard_alert import GuardAlert  # noqa: PLC0415

        d = dict(src_dict)
        alert = GuardAlert.from_dict(d.pop("alert"))

        diff = d.pop("diff")

        guard_change = cls(
            alert=alert,
            diff=diff,
        )

        guard_change.additional_properties = d
        return guard_change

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
