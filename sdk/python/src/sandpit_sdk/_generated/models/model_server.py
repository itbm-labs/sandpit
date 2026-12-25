from __future__ import annotations

from collections.abc import Mapping
from typing import Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelServer")


@_attrs_define
class ModelServer:
    """A model server for an agent: a server on the daemon host, for example
    Ollama, a server on the network, or OpenRouter.

        Attributes:
            provider (str | Unset): The kind of the server: `ollama`, `lmstudio`, `llamacpp`, `vllm`,
                `openai-compatible`, `anthropic-compatible` or `openrouter`. In a
                create, an empty value selects the provider of the setting
                `agent_models`, and `none` selects the model service of the agent.
            name (str | Unset): The name of the model on the server. In a create, an empty value
                selects the only model of a local server.
            base_url (str | Unset): The URL of the server, as a program on the daemon host uses it,
                for example `http://localhost:11434`. In a create, an empty value
                selects the usual address of the provider.
            context_window (int | Unset): The context window of the model in tokens. In a create, 0 selects
                the value that the server tells. Not set in a sandbox when the
                daemon does not know it.
    """

    provider: str | Unset = UNSET
    name: str | Unset = UNSET
    base_url: str | Unset = UNSET
    context_window: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        provider = self.provider

        name = self.name

        base_url = self.base_url

        context_window = self.context_window

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if provider is not UNSET:
            field_dict["provider"] = provider
        if name is not UNSET:
            field_dict["name"] = name
        if base_url is not UNSET:
            field_dict["base_url"] = base_url
        if context_window is not UNSET:
            field_dict["context_window"] = context_window

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider = d.pop("provider", UNSET)

        name = d.pop("name", UNSET)

        base_url = d.pop("base_url", UNSET)

        context_window = d.pop("context_window", UNSET)

        model_server = cls(
            provider=provider,
            name=name,
            base_url=base_url,
            context_window=context_window,
        )

        model_server.additional_properties = d
        return model_server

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
