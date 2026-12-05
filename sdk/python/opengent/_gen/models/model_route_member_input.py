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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_route_member_input_protocol import ModelRouteMemberInputProtocol
from ..models.model_route_member_input_reasoning_effort import (
    ModelRouteMemberInputReasoningEffort,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteMemberInput")



@_attrs_define
class ModelRouteMemberInput:
    """ 
        Attributes:
            provider_id (str):
            backend_model (str):
            protocol (ModelRouteMemberInputProtocol):
            id (Union[Unset, str]): 可选：编辑已有成员时传入原成员 ID 以保持稳定引用（`manual_member_ref` / 规则 `target_member_ref` 不因排序失效）
            backend_route_ref (Union[Unset, str]):
            weight (Union[Unset, int]): 缺省为 1；`weighted` 策略在成员级按权重平滑加权轮转分配请求（成员下多账户轮转共享该成员权重）
            enabled (Union[Unset, bool]): 缺省为 true；为 false 时成员保留在草稿中但不进入发布快照
            reasoning_effort (Union[Unset, ModelRouteMemberInputReasoningEffort]): 可选的成员级默认推理强度覆盖
     """

    provider_id: str
    backend_model: str
    protocol: ModelRouteMemberInputProtocol
    id: Union[Unset, str] = UNSET
    backend_route_ref: Union[Unset, str] = UNSET
    weight: Union[Unset, int] = UNSET
    enabled: Union[Unset, bool] = UNSET
    reasoning_effort: Union[Unset, ModelRouteMemberInputReasoningEffort] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        backend_model = self.backend_model

        protocol = self.protocol.value

        id = self.id

        backend_route_ref = self.backend_route_ref

        weight = self.weight

        enabled = self.enabled

        reasoning_effort: Union[Unset, str] = UNSET
        if not isinstance(self.reasoning_effort, Unset):
            reasoning_effort = self.reasoning_effort.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "backend_model": backend_model,
            "protocol": protocol,
        })
        if id is not UNSET:
            field_dict["id"] = id
        if backend_route_ref is not UNSET:
            field_dict["backend_route_ref"] = backend_route_ref
        if weight is not UNSET:
            field_dict["weight"] = weight
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if reasoning_effort is not UNSET:
            field_dict["reasoning_effort"] = reasoning_effort

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        backend_model = d.pop("backend_model")

        protocol = ModelRouteMemberInputProtocol(d.pop("protocol"))




        id = d.pop("id", UNSET)

        backend_route_ref = d.pop("backend_route_ref", UNSET)

        weight = d.pop("weight", UNSET)

        enabled = d.pop("enabled", UNSET)

        _reasoning_effort = d.pop("reasoning_effort", UNSET)
        reasoning_effort: Union[Unset, ModelRouteMemberInputReasoningEffort]
        if isinstance(_reasoning_effort,  Unset):
            reasoning_effort = UNSET
        else:
            reasoning_effort = ModelRouteMemberInputReasoningEffort(_reasoning_effort)




        model_route_member_input = cls(
            provider_id=provider_id,
            backend_model=backend_model,
            protocol=protocol,
            id=id,
            backend_route_ref=backend_route_ref,
            weight=weight,
            enabled=enabled,
            reasoning_effort=reasoning_effort,
        )


        model_route_member_input.additional_properties = d
        return model_route_member_input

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
