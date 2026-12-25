from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.usage_tokens import UsageTokens


T = TypeVar("T", bound="UsageItem")


@_attrs_define
class UsageItem:
    """The usage of one sandbox, agent, model or day. It has only the names of its group.

    Attributes:
        requests (int): The requests with an answer.
        incomplete_requests (int): The part of `requests` with no numbers or not the last ones, for example because the
            agent stopped the answer.
        tokens (UsageTokens): Numbers of tokens. `total` is `input` + `output` + `cache_read` + `cache_write`.
        subscription_tokens (int): The part of `tokens.total` that a subscription paid. It has no cost.
        sandbox_id (str | Unset):
        sandbox (str | Unset): The name of the sandbox.
        removed (bool | Unset): True when the sandbox does not exist now.
        agent (str | Unset):
        provider (str | Unset): The provider of the model, for example `anthropic`, or `other` for a host that Sandpit
            does not know.
        model (str | Unset): The name that the API gave. It is untrusted, but it has only the characters of a name. It
            is missing when the API gave none.
        day (str | Unset): The day, for example `2026-01-31`.
        cost_usd (float | Unset): The estimated cost in US dollars. It is missing when no request has a price.
        unpriced_models (list[str] | Unset): The models that `cost_usd` does not count, because Sandpit has no price for
            them.
    """

    requests: int
    incomplete_requests: int
    tokens: UsageTokens
    subscription_tokens: int
    sandbox_id: str | Unset = UNSET
    sandbox: str | Unset = UNSET
    removed: bool | Unset = UNSET
    agent: str | Unset = UNSET
    provider: str | Unset = UNSET
    model: str | Unset = UNSET
    day: str | Unset = UNSET
    cost_usd: float | Unset = UNSET
    unpriced_models: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        requests = self.requests

        incomplete_requests = self.incomplete_requests

        tokens = self.tokens.to_dict()

        subscription_tokens = self.subscription_tokens

        sandbox_id = self.sandbox_id

        sandbox = self.sandbox

        removed = self.removed

        agent = self.agent

        provider = self.provider

        model = self.model

        day = self.day

        cost_usd = self.cost_usd

        unpriced_models: list[str] | Unset = UNSET
        if not isinstance(self.unpriced_models, Unset):
            unpriced_models = self.unpriced_models

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "requests": requests,
                "incomplete_requests": incomplete_requests,
                "tokens": tokens,
                "subscription_tokens": subscription_tokens,
            }
        )
        if sandbox_id is not UNSET:
            field_dict["sandbox_id"] = sandbox_id
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if removed is not UNSET:
            field_dict["removed"] = removed
        if agent is not UNSET:
            field_dict["agent"] = agent
        if provider is not UNSET:
            field_dict["provider"] = provider
        if model is not UNSET:
            field_dict["model"] = model
        if day is not UNSET:
            field_dict["day"] = day
        if cost_usd is not UNSET:
            field_dict["cost_usd"] = cost_usd
        if unpriced_models is not UNSET:
            field_dict["unpriced_models"] = unpriced_models

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.usage_tokens import UsageTokens  # noqa: PLC0415

        d = dict(src_dict)
        requests = d.pop("requests")

        incomplete_requests = d.pop("incomplete_requests")

        tokens = UsageTokens.from_dict(d.pop("tokens"))

        subscription_tokens = d.pop("subscription_tokens")

        sandbox_id = d.pop("sandbox_id", UNSET)

        sandbox = d.pop("sandbox", UNSET)

        removed = d.pop("removed", UNSET)

        agent = d.pop("agent", UNSET)

        provider = d.pop("provider", UNSET)

        model = d.pop("model", UNSET)

        day = d.pop("day", UNSET)

        cost_usd = d.pop("cost_usd", UNSET)

        unpriced_models = cast(list[str], d.pop("unpriced_models", UNSET))

        usage_item = cls(
            requests=requests,
            incomplete_requests=incomplete_requests,
            tokens=tokens,
            subscription_tokens=subscription_tokens,
            sandbox_id=sandbox_id,
            sandbox=sandbox,
            removed=removed,
            agent=agent,
            provider=provider,
            model=model,
            day=day,
            cost_usd=cost_usd,
            unpriced_models=unpriced_models,
        )

        usage_item.additional_properties = d
        return usage_item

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
