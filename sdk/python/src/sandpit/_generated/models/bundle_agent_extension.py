from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.model_server import ModelServer


T = TypeVar("T", bound="BundleAgentExtension")


@_attrs_define
class BundleAgentExtension:
    """The settings of the agent of a sandbox in a move bundle.

    Attributes:
        file_sha256 (str | Unset): The SHA-256 of the values of the agent file that the sandbox was
            made with. The bundle does not have the file. A target that has
            no file for the agent gives the problem `agent_unknown`, and a
            target with another file gives a warning.
        model (ModelServer | Unset): A model server for an agent: a server on the daemon host, for example
            Ollama, a server on the network, or OpenRouter.
        ask (bool | Unset): True when the agent keeps its permission prompts.
    """

    file_sha256: str | Unset = UNSET
    model: ModelServer | Unset = UNSET
    ask: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        file_sha256 = self.file_sha256

        model: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model, Unset):
            model = self.model.to_dict()

        ask = self.ask

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if file_sha256 is not UNSET:
            field_dict["file_sha256"] = file_sha256
        if model is not UNSET:
            field_dict["model"] = model
        if ask is not UNSET:
            field_dict["ask"] = ask

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_server import ModelServer  # noqa: PLC0415

        d = dict(src_dict)
        file_sha256 = d.pop("file_sha256", UNSET)

        _model = d.pop("model", UNSET)
        model: ModelServer | Unset
        if isinstance(_model, Unset):
            model = UNSET
        else:
            model = ModelServer.from_dict(_model)

        ask = d.pop("ask", UNSET)

        bundle_agent_extension = cls(
            file_sha256=file_sha256,
            model=model,
            ask=ask,
        )

        bundle_agent_extension.additional_properties = d
        return bundle_agent_extension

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
