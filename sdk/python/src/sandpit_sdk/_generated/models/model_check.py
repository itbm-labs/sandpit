from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.model_server import ModelServer


T = TypeVar("T", bound="ModelCheck")


@_attrs_define
class ModelCheck:
    """
    Attributes:
        agent (str): The name of the agent, as in `createSandbox`.
        model (ModelServer | Unset): A model server for an agent: a server on the daemon host, for example
            Ollama, a server on the network, or OpenRouter.
        list_ (bool | Unset): Get only the models of the server. A model name that is empty,
            or that the server does not have, is then no error.
             Default: False.
    """

    agent: str
    model: ModelServer | Unset = UNSET
    list_: bool | Unset = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    @property
    def list(self) -> bool | Unset:
        """The JSON name of the field list_ (read-only)."""
        return self.list_

    def to_dict(self) -> dict[str, Any]:
        agent = self.agent

        model: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model, Unset):
            model = self.model.to_dict()

        list_ = self.list_

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "agent": agent,
            }
        )
        if model is not UNSET:
            field_dict["model"] = model
        if list_ is not UNSET:
            field_dict["list"] = list_

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_server import ModelServer  # noqa: PLC0415

        d = dict(src_dict)
        agent = d.pop("agent")

        _model = d.pop("model", UNSET)
        model: ModelServer | Unset
        if isinstance(_model, Unset):
            model = UNSET
        else:
            model = ModelServer.from_dict(_model)

        list_ = d.pop("list", UNSET)

        model_check = cls(
            agent=agent,
            model=model,
            list_=list_,
        )

        model_check.additional_properties = d
        return model_check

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
