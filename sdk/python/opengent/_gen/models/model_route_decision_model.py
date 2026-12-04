from collections.abc import Mapping
from typing import (
    TYPE_CHECKING,
    Any,
    BinaryIO,
    Generator,
    Optional,
    TextIO,
    TypeVar,
    Union,
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_route_decision_model_protocol import ModelRouteDecisionModelProtocol
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteDecisionModel")



@_attrs_define
class ModelRouteDecisionModel:
    """ 可选的决策模型配置（D-122）：限定本租户已授权给该项目的自有原生连接（排除外部后端），决策调用独立记账、不落盘回合判定。

        Attributes:
            provider_id (str):
            backend_model (str):
            protocol (ModelRouteDecisionModelProtocol):
            timeout_ms (Union[Unset, int]): 单次决策调用超时（毫秒，默认 3000）；超时或失败自动回退到默认路由顺序
            hints (Union[Unset, list[str]]): 与成员顺序对应的简短用途提示，供决策模型区分成员定位
     """

    provider_id: str
    backend_model: str
    protocol: ModelRouteDecisionModelProtocol
    timeout_ms: Union[Unset, int] = UNSET
    hints: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        backend_model = self.backend_model

        protocol = self.protocol.value

        timeout_ms = self.timeout_ms

        hints: Union[Unset, list[str]] = UNSET
        if not isinstance(self.hints, Unset):
            hints = self.hints




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "backend_model": backend_model,
            "protocol": protocol,
        })
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms
        if hints is not UNSET:
            field_dict["hints"] = hints

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        backend_model = d.pop("backend_model")

        protocol = ModelRouteDecisionModelProtocol(d.pop("protocol"))




        timeout_ms = d.pop("timeout_ms", UNSET)

        hints = cast(list[str], d.pop("hints", UNSET))


        model_route_decision_model = cls(
            provider_id=provider_id,
            backend_model=backend_model,
            protocol=protocol,
            timeout_ms=timeout_ms,
            hints=hints,
        )


        model_route_decision_model.additional_properties = d
        return model_route_decision_model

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
