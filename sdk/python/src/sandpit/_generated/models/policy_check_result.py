from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.policy_check_result_decision import PolicyCheckResultDecision
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.policy_rule import PolicyRule


T = TypeVar("T", bound="PolicyCheckResult")


@_attrs_define
class PolicyCheckResult:
    """
    Attributes:
        decision (PolicyCheckResultDecision):
        rule_id (str):
        reason (str):
        host (str):
        port (int):
        intercept (bool): True when the proxy decrypts TLS for this host.
        rule (PolicyRule | Unset):
        org (bool | Unset): True when a rule of the organisation policy made the decision.
    """

    decision: PolicyCheckResultDecision
    rule_id: str
    reason: str
    host: str
    port: int
    intercept: bool
    rule: PolicyRule | Unset = UNSET
    org: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        decision = self.decision.value

        rule_id = self.rule_id

        reason = self.reason

        host = self.host

        port = self.port

        intercept = self.intercept

        rule: dict[str, Any] | Unset = UNSET
        if not isinstance(self.rule, Unset):
            rule = self.rule.to_dict()

        org = self.org

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "decision": decision,
                "rule_id": rule_id,
                "reason": reason,
                "host": host,
                "port": port,
                "intercept": intercept,
            }
        )
        if rule is not UNSET:
            field_dict["rule"] = rule
        if org is not UNSET:
            field_dict["org"] = org

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.policy_rule import PolicyRule  # noqa: PLC0415

        d = dict(src_dict)
        decision = PolicyCheckResultDecision(d.pop("decision"))

        rule_id = d.pop("rule_id")

        reason = d.pop("reason")

        host = d.pop("host")

        port = d.pop("port")

        intercept = d.pop("intercept")

        _rule = d.pop("rule", UNSET)
        rule: PolicyRule | Unset
        if isinstance(_rule, Unset):
            rule = UNSET
        else:
            rule = PolicyRule.from_dict(_rule)

        org = d.pop("org", UNSET)

        policy_check_result = cls(
            decision=decision,
            rule_id=rule_id,
            reason=reason,
            host=host,
            port=port,
            intercept=intercept,
            rule=rule,
            org=org,
        )

        policy_check_result.additional_properties = d
        return policy_check_result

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
