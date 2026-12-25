from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="UsageTokens")


@_attrs_define
class UsageTokens:
    """Numbers of tokens. `total` is `input` + `output` + `cache_read` + `cache_write`.

    Attributes:
        input_ (int): The tokens of the prompts that did not use the cache.
        output (int): The tokens that the models wrote, with their reasoning.
        cache_read (int): The tokens of the prompts from the cache of the provider.
        cache_write (int): The tokens of the prompts that went to the cache.
        reasoning (int): The part of `output` that is reasoning.
        total (int):
    """

    input_: int
    output: int
    cache_read: int
    cache_write: int
    reasoning: int
    total: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def input(self) -> int:
        """The JSON name of the field input_ (read-only)."""
        return self.input_

    def to_dict(self) -> dict[str, Any]:
        input_ = self.input_

        output = self.output

        cache_read = self.cache_read

        cache_write = self.cache_write

        reasoning = self.reasoning

        total = self.total

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "input": input_,
                "output": output,
                "cache_read": cache_read,
                "cache_write": cache_write,
                "reasoning": reasoning,
                "total": total,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        input_ = d.pop("input")

        output = d.pop("output")

        cache_read = d.pop("cache_read")

        cache_write = d.pop("cache_write")

        reasoning = d.pop("reasoning")

        total = d.pop("total")

        usage_tokens = cls(
            input_=input_,
            output=output,
            cache_read=cache_read,
            cache_write=cache_write,
            reasoning=reasoning,
            total=total,
        )

        usage_tokens.additional_properties = d
        return usage_tokens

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
