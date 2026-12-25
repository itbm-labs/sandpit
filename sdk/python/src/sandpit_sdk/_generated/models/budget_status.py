from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.budget_status_source import BudgetStatusSource
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.budget import Budget


T = TypeVar("T", bound="BudgetStatus")


@_attrs_define
class BudgetStatus:
    """
    Attributes:
        budget (Budget): A limit for the tokens or the money of a sandbox.
        limited (bool): True when the budget has a limit.
        source (BudgetStatusSource): Where the budget comes from.
        used_tokens (int):
        used_cost_usd (float):
        exceeded (bool): True when the sandbox used its budget.
        blocked (bool): True when the daemon refuses more requests of the sandbox to the model APIs.
        unpriced_models (list[str]): The models that `used_cost_usd` does not count, because Sandpit has no price for
            them.
        since (datetime.datetime | Unset): The start of the period. It is missing for `total`.
        until (datetime.datetime | Unset): The time when the budget starts again. It is missing for `total`.
    """

    budget: Budget
    limited: bool
    source: BudgetStatusSource
    used_tokens: int
    used_cost_usd: float
    exceeded: bool
    blocked: bool
    unpriced_models: list[str]
    since: datetime.datetime | Unset = UNSET
    until: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        budget = self.budget.to_dict()

        limited = self.limited

        source = self.source.value

        used_tokens = self.used_tokens

        used_cost_usd = self.used_cost_usd

        exceeded = self.exceeded

        blocked = self.blocked

        unpriced_models = self.unpriced_models

        since: str | Unset = UNSET
        if not isinstance(self.since, Unset):
            since = self.since.isoformat()

        until: str | Unset = UNSET
        if not isinstance(self.until, Unset):
            until = self.until.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "budget": budget,
                "limited": limited,
                "source": source,
                "used_tokens": used_tokens,
                "used_cost_usd": used_cost_usd,
                "exceeded": exceeded,
                "blocked": blocked,
                "unpriced_models": unpriced_models,
            }
        )
        if since is not UNSET:
            field_dict["since"] = since
        if until is not UNSET:
            field_dict["until"] = until

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.budget import Budget  # noqa: PLC0415

        d = dict(src_dict)
        budget = Budget.from_dict(d.pop("budget"))

        limited = d.pop("limited")

        source = BudgetStatusSource(d.pop("source"))

        used_tokens = d.pop("used_tokens")

        used_cost_usd = d.pop("used_cost_usd")

        exceeded = d.pop("exceeded")

        blocked = d.pop("blocked")

        unpriced_models = cast(list[str], d.pop("unpriced_models"))

        _since = d.pop("since", UNSET)
        since: datetime.datetime | Unset
        if isinstance(_since, Unset):
            since = UNSET
        else:
            since = datetime.datetime.fromisoformat(_since)

        _until = d.pop("until", UNSET)
        until: datetime.datetime | Unset
        if isinstance(_until, Unset):
            until = UNSET
        else:
            until = datetime.datetime.fromisoformat(_until)

        budget_status = cls(
            budget=budget,
            limited=limited,
            source=source,
            used_tokens=used_tokens,
            used_cost_usd=used_cost_usd,
            exceeded=exceeded,
            blocked=blocked,
            unpriced_models=unpriced_models,
            since=since,
            until=until,
        )

        budget_status.additional_properties = d
        return budget_status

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
