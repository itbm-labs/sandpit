from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.policy_rule_kit_phase import PolicyRuleKitPhase
from ..models.policy_rule_source import PolicyRuleSource
from ..models.rule_decision import RuleDecision
from ..models.rule_kind import RuleKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="PolicyRule")


@_attrs_define
class PolicyRule:
    """
    Attributes:
        id (str):
        decision (RuleDecision):
        kind (RuleKind): `network` allows or denies connections to hosts. `http` narrows an
            allowed host to some methods and paths. `group` allows the hosts of
            groups (see `GET /v1/policy/groups`).
        hosts (list[str]): The host patterns. For the kind `group`, these are all hosts of
            the groups. A group can allow only some downloads from a host:
            see `downloads` of `GET /v1/policy/groups`.
        source (PolicyRuleSource): Where the rule comes from. `env` is a rule of an environment file
            (`sandpit env up`). It always has a sandbox. `org` is a rule of
            the organisation policy. `kit` is a rule of a kit of the
            sandbox.
        groups (list[str] | Unset): The names of the groups. Set only for the kind `group`.
        methods (list[str] | Unset):
        paths (list[str] | Unset):
        sandbox (str | Unset): Empty for a global rule.
        locked (bool | Unset): True for a rule of the organisation policy. A locked rule cannot be removed or changed.
        kit_phase (PolicyRuleKitPhase | Unset): The kit phase of a kit rule: `install` (only while the install
            hooks of the kits run) or `runtime` (after the install). Set
            only for the source `kit`.
        existed (bool | Unset): True in the answer of `POST /v1/policy/rules` when the policy had
            the same rule already. The daemon then adds no second rule.
        warnings (list[str] | Unset): The reasons why the rule has no effect now, or not the effect
            that the user expects. Only the answer of
            `POST /v1/policy/rules` has them.
    """

    id: str
    decision: RuleDecision
    kind: RuleKind
    hosts: list[str]
    source: PolicyRuleSource
    groups: list[str] | Unset = UNSET
    methods: list[str] | Unset = UNSET
    paths: list[str] | Unset = UNSET
    sandbox: str | Unset = UNSET
    locked: bool | Unset = UNSET
    kit_phase: PolicyRuleKitPhase | Unset = UNSET
    existed: bool | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        decision = self.decision.value

        kind = self.kind.value

        hosts = self.hosts

        source = self.source.value

        groups: list[str] | Unset = UNSET
        if not isinstance(self.groups, Unset):
            groups = self.groups

        methods: list[str] | Unset = UNSET
        if not isinstance(self.methods, Unset):
            methods = self.methods

        paths: list[str] | Unset = UNSET
        if not isinstance(self.paths, Unset):
            paths = self.paths

        sandbox = self.sandbox

        locked = self.locked

        kit_phase: str | Unset = UNSET
        if not isinstance(self.kit_phase, Unset):
            kit_phase = self.kit_phase.value

        existed = self.existed

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "decision": decision,
                "kind": kind,
                "hosts": hosts,
                "source": source,
            }
        )
        if groups is not UNSET:
            field_dict["groups"] = groups
        if methods is not UNSET:
            field_dict["methods"] = methods
        if paths is not UNSET:
            field_dict["paths"] = paths
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if locked is not UNSET:
            field_dict["locked"] = locked
        if kit_phase is not UNSET:
            field_dict["kit_phase"] = kit_phase
        if existed is not UNSET:
            field_dict["existed"] = existed
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        decision = RuleDecision(d.pop("decision"))

        kind = RuleKind(d.pop("kind"))

        hosts = cast(list[str], d.pop("hosts"))

        source = PolicyRuleSource(d.pop("source"))

        groups = cast(list[str], d.pop("groups", UNSET))

        methods = cast(list[str], d.pop("methods", UNSET))

        paths = cast(list[str], d.pop("paths", UNSET))

        sandbox = d.pop("sandbox", UNSET)

        locked = d.pop("locked", UNSET)

        _kit_phase = d.pop("kit_phase", UNSET)
        kit_phase: PolicyRuleKitPhase | Unset
        if isinstance(_kit_phase, Unset):
            kit_phase = UNSET
        else:
            kit_phase = PolicyRuleKitPhase(_kit_phase)

        existed = d.pop("existed", UNSET)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        policy_rule = cls(
            id=id,
            decision=decision,
            kind=kind,
            hosts=hosts,
            source=source,
            groups=groups,
            methods=methods,
            paths=paths,
            sandbox=sandbox,
            locked=locked,
            kit_phase=kit_phase,
            existed=existed,
            warnings=warnings,
        )

        policy_rule.additional_properties = d
        return policy_rule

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
