from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.approval_answer_decision import ApprovalAnswerDecision
from ..models.approval_answer_scope import ApprovalAnswerScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="ApprovalAnswer")


@_attrs_define
class ApprovalAnswer:
    """
    Attributes:
        decision (ApprovalAnswerDecision):
        scope (ApprovalAnswerScope | Unset): The scope of an allow.

            For a `network` approval, `once` allows this connection only.
            `sandbox` also adds an allow rule for the sandbox. `always` also
            adds a global allow rule.

            For an `ssh-sign` approval, `once` allows this signature only.
            `sandbox` allows all signatures with this key until the sandbox
            stops. `always` gives `invalid_argument`. An `ssh-sign` answer
            adds no rule.

            For a `browser` approval, `once` opens this URL only. `sandbox`
            lasts until the sandbox stops. `always` gives
            `invalid_argument`. A `browser` answer adds no rule.

            For a `kit` approval, `once` allows this create or recreate
            only. `always` also stores a grant for the kits. `sandbox` gives
            `invalid_argument`.

            A deny blocks this request only and adds no rule, so its scope
            must be `once`; another scope gives `invalid_argument`.
             Default: ApprovalAnswerScope.ONCE.
        reject (list[str] | Unset): For an allow of a `kit` approval: the optional capability types
            to turn off. Not valid for the other kinds.
    """

    decision: ApprovalAnswerDecision
    scope: ApprovalAnswerScope | Unset = ApprovalAnswerScope.ONCE
    reject: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        decision = self.decision.value

        scope: str | Unset = UNSET
        if not isinstance(self.scope, Unset):
            scope = self.scope.value

        reject: list[str] | Unset = UNSET
        if not isinstance(self.reject, Unset):
            reject = self.reject

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "decision": decision,
            }
        )
        if scope is not UNSET:
            field_dict["scope"] = scope
        if reject is not UNSET:
            field_dict["reject"] = reject

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        decision = ApprovalAnswerDecision(d.pop("decision"))

        _scope = d.pop("scope", UNSET)
        scope: ApprovalAnswerScope | Unset
        if isinstance(_scope, Unset):
            scope = UNSET
        else:
            scope = ApprovalAnswerScope(_scope)

        reject = cast(list[str], d.pop("reject", UNSET))

        approval_answer = cls(
            decision=decision,
            scope=scope,
            reject=reject,
        )

        approval_answer.additional_properties = d
        return approval_answer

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
