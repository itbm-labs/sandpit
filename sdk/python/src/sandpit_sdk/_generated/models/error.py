from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Error")


@_attrs_define
class Error:
    """
    Attributes:
        code (str): A stable code: `invalid_argument` (400), `unauthenticated`
            (401), `forbidden` (403), `not_found` (404), `conflict` (409),
            `too_many_requests` (429), `not_implemented` (501),
            `unavailable` (503) or `internal` (500).
        message (str):
        hint (str | Unset): A command or action that can correct the error.
        reason (str | Unset): A stable detail code for some errors. A client can use it
            together with `code`. The values are:

            - `kit_invalid`: a kit is not valid.
            - `kit_too_large`: a kit is larger than a limit.
            - `kit_capability_unsupported`: a kit needs a capability type
              that this daemon does not support. The message names the
              type.
            - `kit_approval_required`: the kits ask for more than their
              grant, and the daemon cannot ask for an approval.
            - `kit_credential_missing`: a kit needs a credential that has
              no secret.
            - `org_locked`: the organisation policy does not allow the
              change.
            - `org_policy_invalid`: the organisation policy is not valid or
              has expired, so the daemon refuses the request.
            - `insufficient_scope`: the token does not have the scope that
              the operation needs.
            - `display_off`: the sandbox has no display. The display is
              fixed at create.
            - `port_closed`: no server listens on the port in the sandbox.
            - `builder_lost`: the builder sandbox with the build cache did
              not start, and the daemon removed it. Try again one time.
            - `host_only`: only a client on the computer of the daemon can
              change the setting.
            - `sensitive_folder`: the workspace or a mount is the home folder
              of the user, holds it, or has keys or logins. The message
              names what an agent can read there.
            - `agent_running`: the agent session runs already, so a request
              cannot give it arguments.
    """

    code: str
    message: str
    hint: str | Unset = UNSET
    reason: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        code = self.code

        message = self.message

        hint = self.hint

        reason = self.reason

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "code": code,
                "message": message,
            }
        )
        if hint is not UNSET:
            field_dict["hint"] = hint
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = d.pop("code")

        message = d.pop("message")

        hint = d.pop("hint", UNSET)

        reason = d.pop("reason", UNSET)

        error = cls(
            code=code,
            message=message,
            hint=hint,
            reason=reason,
        )

        error.additional_properties = d
        return error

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
