from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.policy_rule_create_source import PolicyRuleCreateSource
from ..models.rule_decision import RuleDecision
from ..models.rule_kind import RuleKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="PolicyRuleCreate")


@_attrs_define
class PolicyRuleCreate:
    """
    Attributes:
        decision (RuleDecision):
        kind (RuleKind): `network` allows or denies connections to hosts. `http` narrows an
            allowed host to some methods and paths. `group` allows the hosts of
            groups (see `GET /v1/policy/groups`).
        hosts (list[str]): The host patterns. The kinds `network` and `http` need at least
            one. For the kind `group`, send an empty list.
        groups (list[str] | Unset): The names of groups, for the kind `group`.
        methods (list[str] | Unset):
        paths (list[str] | Unset):
        sandbox (str | Unset):
        source (PolicyRuleCreateSource | Unset): `user` (the default), or `env` for a rule of an environment file.
            A rule with the source `env` must have a sandbox.
             Default: PolicyRuleCreateSource.POLICY_RULE_CREATE_SOURCE_USER.
    """

    decision: RuleDecision
    kind: RuleKind
    hosts: list[str]
    groups: list[str] | Unset = UNSET
    methods: list[str] | Unset = UNSET
    paths: list[str] | Unset = UNSET
    sandbox: str | Unset = UNSET
    source: PolicyRuleCreateSource | Unset = PolicyRuleCreateSource.POLICY_RULE_CREATE_SOURCE_USER
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        decision = self.decision.value

        kind = self.kind.value

        hosts = self.hosts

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

        source: str | Unset = UNSET
        if not isinstance(self.source, Unset):
            source = self.source.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "decision": decision,
                "kind": kind,
                "hosts": hosts,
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
        if source is not UNSET:
            field_dict["source"] = source

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        decision = RuleDecision(d.pop("decision"))

        kind = RuleKind(d.pop("kind"))

        hosts = cast(list[str], d.pop("hosts"))

        groups = cast(list[str], d.pop("groups", UNSET))

        methods = cast(list[str], d.pop("methods", UNSET))

        paths = cast(list[str], d.pop("paths", UNSET))

        sandbox = d.pop("sandbox", UNSET)

        _source = d.pop("source", UNSET)
        source: PolicyRuleCreateSource | Unset
        if isinstance(_source, Unset):
            source = UNSET
        else:
            source = PolicyRuleCreateSource(_source)

        policy_rule_create = cls(
            decision=decision,
            kind=kind,
            hosts=hosts,
            groups=groups,
            methods=methods,
            paths=paths,
            sandbox=sandbox,
            source=source,
        )

        policy_rule_create.additional_properties = d
        return policy_rule_create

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
