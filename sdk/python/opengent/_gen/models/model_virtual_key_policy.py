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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_endpoints import ModelGatewayEndpoints





T = TypeVar("T", bound="ModelVirtualKeyPolicy")



@_attrs_define
class ModelVirtualKeyPolicy:
    """ 
        Attributes:
            enabled (bool): 租户安全策略 `allow_model_virtual_keys`
            max_ttl_days (int):
            default_ttl_days (int):
            gateway_available (bool): 部署是否开放了实例外推理入口（`model_gateway.enabled` 且配置了 `model_gateway.public_url`）
            endpoints (Union[Unset, ModelGatewayEndpoints]): 实例外推理入口（`model_gateway.public_url`）的各协议地址，可直接作为客户端的 Base URL
     """

    enabled: bool
    max_ttl_days: int
    default_ttl_days: int
    gateway_available: bool
    endpoints: Union[Unset, 'ModelGatewayEndpoints'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_endpoints import ModelGatewayEndpoints
        enabled = self.enabled

        max_ttl_days = self.max_ttl_days

        default_ttl_days = self.default_ttl_days

        gateway_available = self.gateway_available

        endpoints: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.endpoints, Unset):
            endpoints = self.endpoints.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "enabled": enabled,
            "max_ttl_days": max_ttl_days,
            "default_ttl_days": default_ttl_days,
            "gateway_available": gateway_available,
        })
        if endpoints is not UNSET:
            field_dict["endpoints"] = endpoints

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_endpoints import ModelGatewayEndpoints
        d = dict(src_dict)
        enabled = d.pop("enabled")

        max_ttl_days = d.pop("max_ttl_days")

        default_ttl_days = d.pop("default_ttl_days")

        gateway_available = d.pop("gateway_available")

        _endpoints = d.pop("endpoints", UNSET)
        endpoints: Union[Unset, ModelGatewayEndpoints]
        if isinstance(_endpoints,  Unset):
            endpoints = UNSET
        else:
            endpoints = ModelGatewayEndpoints.from_dict(_endpoints)




        model_virtual_key_policy = cls(
            enabled=enabled,
            max_ttl_days=max_ttl_days,
            default_ttl_days=default_ttl_days,
            gateway_available=gateway_available,
            endpoints=endpoints,
        )


        model_virtual_key_policy.additional_properties = d
        return model_virtual_key_policy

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
