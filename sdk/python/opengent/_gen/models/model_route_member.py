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
            plugin_key (Union[Unset, str]): 发布版本中记录的插件；草稿成员省略
     """

    provider_id: str
    backend_model: str
    backend_route_ref: str
    protocol: ModelRouteMemberProtocol
    priority: int
    weight: int
    plugin_key: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        backend_model = self.backend_model

        backend_route_ref = self.backend_route_ref

        protocol = self.protocol.value

        priority = self.priority

        weight = self.weight

        plugin_key = self.plugin_key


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
        if plugin_key is not UNSET:
            field_dict["plugin_key"] = plugin_key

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

        plugin_key = d.pop("plugin_key", UNSET)

        model_route_member = cls(
            provider_id=provider_id,
            backend_model=backend_model,
            backend_route_ref=backend_route_ref,
            protocol=protocol,
            priority=priority,
            weight=weight,
            plugin_key=plugin_key,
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
