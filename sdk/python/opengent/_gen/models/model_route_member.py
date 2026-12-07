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

from ..models.model_route_member_protocol import ModelRouteMemberProtocol
from ..models.model_route_member_reasoning_effort import ModelRouteMemberReasoningEffort
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteMember")



@_attrs_define
class ModelRouteMember:
    """ 
        Attributes:
            provider_id (str):
            backend_model (str):
            backend_route_ref (str):
            protocol (ModelRouteMemberProtocol):
            priority (int): 从 0 开始，越小越先尝试（成员列表中的顺序）
            weight (int): 1–100；`weighted` 策略的权重
            id (Union[Unset, str]): 草稿成员行的稳定标识（`mrm_...`），供手动指定成员与内容路由规则稳定引用（D-124）
            plugin_key (Union[Unset, str]): 发布版本中记录的插件；草稿成员省略
            enabled (Union[Unset, bool]): 该成员是否启用；停用后留在草稿中但发布时不参与路由（D-124） Default: True.
            reasoning_effort (Union[Unset, ModelRouteMemberReasoningEffort]): 可选的成员级默认推理强度覆盖（D-124）
     """

    provider_id: str
    backend_model: str
    backend_route_ref: str
    protocol: ModelRouteMemberProtocol
    priority: int
    weight: int
    id: Union[Unset, str] = UNSET
    plugin_key: Union[Unset, str] = UNSET
    enabled: Union[Unset, bool] = True
    reasoning_effort: Union[Unset, ModelRouteMemberReasoningEffort] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        backend_model = self.backend_model

        backend_route_ref = self.backend_route_ref

        protocol = self.protocol.value

        priority = self.priority

        weight = self.weight

        id = self.id

        plugin_key = self.plugin_key

        enabled = self.enabled

        reasoning_effort: Union[Unset, str] = UNSET
        if not isinstance(self.reasoning_effort, Unset):
            reasoning_effort = self.reasoning_effort.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "backend_model": backend_model,
            "backend_route_ref": backend_route_ref,
            "protocol": protocol,
            "priority": priority,
            "weight": weight,
        })
        if id is not UNSET:
            field_dict["id"] = id
        if plugin_key is not UNSET:
            field_dict["plugin_key"] = plugin_key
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

        backend_route_ref = d.pop("backend_route_ref")

        protocol = ModelRouteMemberProtocol(d.pop("protocol"))




        priority = d.pop("priority")

        weight = d.pop("weight")

        id = d.pop("id", UNSET)

        plugin_key = d.pop("plugin_key", UNSET)

        enabled = d.pop("enabled", UNSET)

        _reasoning_effort = d.pop("reasoning_effort", UNSET)
        reasoning_effort: Union[Unset, ModelRouteMemberReasoningEffort]
        if isinstance(_reasoning_effort,  Unset):
            reasoning_effort = UNSET
        else:
            reasoning_effort = ModelRouteMemberReasoningEffort(_reasoning_effort)




        model_route_member = cls(
            provider_id=provider_id,
            backend_model=backend_model,
            backend_route_ref=backend_route_ref,
            protocol=protocol,
            priority=priority,
            weight=weight,
            id=id,
            plugin_key=plugin_key,
            enabled=enabled,
            reasoning_effort=reasoning_effort,
        )


        model_route_member.additional_properties = d
        return model_route_member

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
