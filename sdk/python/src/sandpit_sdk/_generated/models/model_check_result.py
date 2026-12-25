from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.model_info import ModelInfo
    from ..models.model_server import ModelServer


T = TypeVar("T", bound="ModelCheckResult")


@_attrs_define
class ModelCheckResult:
    """
    Attributes:
        model (ModelServer | Unset): A model server for an agent: a server on the daemon host, for example
            Ollama, a server on the network, or OpenRouter.
        models (list[ModelInfo] | Unset): The models of the server. Not set when the server does not give
            them, for example because the list needs a key. The names come
            from the server, so they are untrusted.
        warnings (list[str] | Unset): The warnings that the new sandbox gets.
    """

    model: ModelServer | Unset = UNSET
    models: list[ModelInfo] | Unset = UNSET
    warnings: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        model: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model, Unset):
            model = self.model.to_dict()

        models: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.models, Unset):
            models = []
            for models_item_data in self.models:
                models_item = models_item_data.to_dict()
                models.append(models_item)

        warnings: list[str] | Unset = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = self.warnings

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if model is not UNSET:
            field_dict["model"] = model
        if models is not UNSET:
            field_dict["models"] = models
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict

    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_info import ModelInfo  # noqa: PLC0415
        from ..models.model_server import ModelServer  # noqa: PLC0415

        d = dict(src_dict)
        _model = d.pop("model", UNSET)
        model: ModelServer | Unset
        if isinstance(_model, Unset):
            model = UNSET
        else:
            model = ModelServer.from_dict(_model)

        _models = d.pop("models", UNSET)
        models: list[ModelInfo] | Unset = UNSET
        if _models is not UNSET:
            models = []
            for models_item_data in _models:
                models_item = ModelInfo.from_dict(models_item_data)

                models.append(models_item)

        warnings = cast(list[str], d.pop("warnings", UNSET))

        model_check_result = cls(
            model=model,
            models=models,
            warnings=warnings,
        )

        model_check_result.additional_properties = d
        return model_check_result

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
