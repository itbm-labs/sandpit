from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.budget_action import BudgetAction
from ..models.budget_period import BudgetPeriod
from ..types import UNSET, Unset

T = TypeVar("T", bound="Budget")


@_attrs_define
class Budget:
    """A limit for the tokens or the money of a sandbox.

    Attributes:
        tokens (int | Unset): The largest number of tokens, also those of the cache.
        cost_usd (float | Unset): The largest estimated cost in US dollars.
        period (BudgetPeriod | Unset): The time after which the budget starts again. `total` is the whole life of the
            sandbox. Without it, it is `total`.
        action (BudgetAction | Unset): `alert` sends an alert when 80% and 100% of the budget are used.
            `block` also refuses more requests to the model APIs. Without
            it, it is `alert`.
    """

    tokens: int | Unset = UNSET
    cost_usd: float | Unset = UNSET
    period: BudgetPeriod | Unset = UNSET
    action: BudgetAction | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        tokens = self.tokens

        cost_usd = self.cost_usd

        period: str | Unset = UNSET
        if not isinstance(self.period, Unset):
            period = self.period.value

        action: str | Unset = UNSET
        if not isinstance(self.action, Unset):
            action = self.action.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if tokens is not UNSET:
            field_dict["tokens"] = tokens
        if cost_usd is not UNSET:
            field_dict["cost_usd"] = cost_usd
        if period is not UNSET:
            field_dict["period"] = period
        if action is not UNSET:
            field_dict["action"] = action

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tokens = d.pop("tokens", UNSET)

        cost_usd = d.pop("cost_usd", UNSET)

        _period = d.pop("period", UNSET)
        period: BudgetPeriod | Unset
        if isinstance(_period, Unset):
            period = UNSET
        else:
            period = BudgetPeriod(_period)

        _action = d.pop("action", UNSET)
        action: BudgetAction | Unset
        if isinstance(_action, Unset):
            action = UNSET
        else:
            action = BudgetAction(_action)

        budget = cls(
            tokens=tokens,
            cost_usd=cost_usd,
            period=period,
            action=action,
        )

        budget.additional_properties = d
        return budget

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
