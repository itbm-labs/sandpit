from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.org_policy_mode import OrgPolicyMode
from ..models.org_policy_state import OrgPolicyState
from ..models.org_switch import OrgSwitch
from ..models.preset import Preset
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.org_constraints import OrgConstraints
    from ..models.policy_rule import PolicyRule


T = TypeVar("T", bound="OrgPolicy")


@_attrs_define
class OrgPolicy:
    """
    Attributes:
        state (OrgPolicyState): `none`: the host has no organisation policy. `active`: the bundle is
            valid. `invalid`: the bundle is not valid. `expired`: the bundle is
            past its end date. With `invalid` and `expired`, the daemon refuses
            new sandboxes and the network of the running sandboxes.
        dir_ (str): The folder of the bundle.
        name (str | Unset):
        serial (int | Unset):
        issued (datetime.datetime | Unset):
        expires (datetime.datetime | Unset):
        key_id (str | Unset): The ID of the minisign key that signed the bundle.
        error (str | Unset): Why the bundle is not valid.
        mode (OrgPolicyMode | Unset): `closed`: a host needs an allow rule of the organisation policy. `open`: the rules
            of the user also apply.
        preset (Preset | Unset):
        max_preset (Preset | Unset):
        approvals (OrgSwitch | Unset): `allowed`: the user can use the feature. `off`: the organisation policy turns the
            feature off.
        decision_hooks (int | Unset): The number of decision hooks of the organisation policy.
        rules (list[PolicyRule] | Unset): The locked rules of the organisation policy.
        constraints (OrgConstraints | Unset): The limits that the organisation policy puts on the settings of the user.
            An empty list means no limit.
    """

    state: OrgPolicyState
    dir_: str
    name: str | Unset = UNSET
    serial: int | Unset = UNSET
    issued: datetime.datetime | Unset = UNSET
    expires: datetime.datetime | Unset = UNSET
    key_id: str | Unset = UNSET
    error: str | Unset = UNSET
    mode: OrgPolicyMode | Unset = UNSET
    preset: Preset | Unset = UNSET
    max_preset: Preset | Unset = UNSET
    approvals: OrgSwitch | Unset = UNSET
    decision_hooks: int | Unset = UNSET
    rules: list[PolicyRule] | Unset = UNSET
    constraints: OrgConstraints | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def dir(self) -> str:
        """The JSON name of the field dir_ (read-only)."""
        return self.dir_

    def to_dict(self) -> dict[str, Any]:
        state = self.state.value

        dir_ = self.dir_

        name = self.name

        serial = self.serial

        issued: str | Unset = UNSET
        if not isinstance(self.issued, Unset):
            issued = self.issued.isoformat()

        expires: str | Unset = UNSET
        if not isinstance(self.expires, Unset):
            expires = self.expires.isoformat()

        key_id = self.key_id

        error = self.error

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        preset: str | Unset = UNSET
        if not isinstance(self.preset, Unset):
            preset = self.preset.value

        max_preset: str | Unset = UNSET
        if not isinstance(self.max_preset, Unset):
            max_preset = self.max_preset.value

        approvals: str | Unset = UNSET
        if not isinstance(self.approvals, Unset):
            approvals = self.approvals.value

        decision_hooks = self.decision_hooks

        rules: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.rules, Unset):
            rules = []
            for rules_item_data in self.rules:
                rules_item = rules_item_data.to_dict()
                rules.append(rules_item)

        constraints: dict[str, Any] | Unset = UNSET
        if not isinstance(self.constraints, Unset):
            constraints = self.constraints.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "state": state,
                "dir": dir_,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name
        if serial is not UNSET:
            field_dict["serial"] = serial
        if issued is not UNSET:
            field_dict["issued"] = issued
        if expires is not UNSET:
            field_dict["expires"] = expires
        if key_id is not UNSET:
            field_dict["key_id"] = key_id
        if error is not UNSET:
            field_dict["error"] = error
        if mode is not UNSET:
            field_dict["mode"] = mode
        if preset is not UNSET:
            field_dict["preset"] = preset
        if max_preset is not UNSET:
            field_dict["max_preset"] = max_preset
        if approvals is not UNSET:
            field_dict["approvals"] = approvals
        if decision_hooks is not UNSET:
            field_dict["decision_hooks"] = decision_hooks
        if rules is not UNSET:
            field_dict["rules"] = rules
        if constraints is not UNSET:
            field_dict["constraints"] = constraints

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.org_constraints import OrgConstraints  # noqa: PLC0415
        from ..models.policy_rule import PolicyRule  # noqa: PLC0415

        d = dict(src_dict)
        state = OrgPolicyState(d.pop("state"))

        dir_ = d.pop("dir")

        name = d.pop("name", UNSET)

        serial = d.pop("serial", UNSET)

        _issued = d.pop("issued", UNSET)
        issued: datetime.datetime | Unset
        if isinstance(_issued, Unset):
            issued = UNSET
        else:
            issued = datetime.datetime.fromisoformat(_issued)

        _expires = d.pop("expires", UNSET)
        expires: datetime.datetime | Unset
        if isinstance(_expires, Unset):
            expires = UNSET
        else:
            expires = datetime.datetime.fromisoformat(_expires)

        key_id = d.pop("key_id", UNSET)

        error = d.pop("error", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: OrgPolicyMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = OrgPolicyMode(_mode)

        _preset = d.pop("preset", UNSET)
        preset: Preset | Unset
        if isinstance(_preset, Unset):
            preset = UNSET
        else:
            preset = Preset(_preset)

        _max_preset = d.pop("max_preset", UNSET)
        max_preset: Preset | Unset
        if isinstance(_max_preset, Unset):
            max_preset = UNSET
        else:
            max_preset = Preset(_max_preset)

        _approvals = d.pop("approvals", UNSET)
        approvals: OrgSwitch | Unset
        if isinstance(_approvals, Unset):
            approvals = UNSET
        else:
            approvals = OrgSwitch(_approvals)

        decision_hooks = d.pop("decision_hooks", UNSET)

        _rules = d.pop("rules", UNSET)
        rules: list[PolicyRule] | Unset = UNSET
        if _rules is not UNSET:
            rules = []
            for rules_item_data in _rules:
                rules_item = PolicyRule.from_dict(rules_item_data)

                rules.append(rules_item)

        _constraints = d.pop("constraints", UNSET)
        constraints: OrgConstraints | Unset
        if isinstance(_constraints, Unset):
            constraints = UNSET
        else:
            constraints = OrgConstraints.from_dict(_constraints)

        org_policy = cls(
            state=state,
            dir_=dir_,
            name=name,
            serial=serial,
            issued=issued,
            expires=expires,
            key_id=key_id,
            error=error,
            mode=mode,
            preset=preset,
            max_preset=max_preset,
            approvals=approvals,
            decision_hooks=decision_hooks,
            rules=rules,
            constraints=constraints,
        )

        org_policy.additional_properties = d
        return org_policy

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
