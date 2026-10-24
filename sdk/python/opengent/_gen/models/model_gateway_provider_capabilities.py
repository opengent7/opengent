from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_gateway_management_tier import ModelGatewayManagementTier
from ..models.model_gateway_provider_capabilities_plugin_key import (
  ModelGatewayProviderCapabilitiesPluginKey,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_provider_capability import ModelGatewayProviderCapability





T = TypeVar("T", bound="ModelGatewayProviderCapabilities")



@_attrs_define
class ModelGatewayProviderCapabilities:
    """ 
        Attributes:
            provider_id (str):
            plugin_key (ModelGatewayProviderCapabilitiesPluginKey):
            plugin_version (str):
            available_tiers (list[ModelGatewayManagementTier]): 连接具备的管理级别：外部连接总有 `inference`，管理级别 `self` 且级别探测 `ok` 时另有
                `self`，`dedicated` 满足隔离条件时另有 `self` 与 `dedicated`；自有内核为空
            items (list['ModelGatewayProviderCapability']):
     """

    provider_id: str
    plugin_key: ModelGatewayProviderCapabilitiesPluginKey
    plugin_version: str
    available_tiers: list[ModelGatewayManagementTier]
    items: list['ModelGatewayProviderCapability']
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_provider_capability import (
          ModelGatewayProviderCapability,
        )
        provider_id = self.provider_id

        plugin_key = self.plugin_key.value

        plugin_version = self.plugin_version

        available_tiers = []
        for available_tiers_item_data in self.available_tiers:
            available_tiers_item = available_tiers_item_data.value
            available_tiers.append(available_tiers_item)



        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "plugin_key": plugin_key,
            "plugin_version": plugin_version,
            "available_tiers": available_tiers,
            "items": items,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_provider_capability import (
          ModelGatewayProviderCapability,
        )
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        plugin_key = ModelGatewayProviderCapabilitiesPluginKey(d.pop("plugin_key"))




        plugin_version = d.pop("plugin_version")

        available_tiers = []
        _available_tiers = d.pop("available_tiers")
        for available_tiers_item_data in (_available_tiers):
            available_tiers_item = ModelGatewayManagementTier(available_tiers_item_data)



            available_tiers.append(available_tiers_item)


        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = ModelGatewayProviderCapability.from_dict(items_item_data)



            items.append(items_item)


        model_gateway_provider_capabilities = cls(
            provider_id=provider_id,
            plugin_key=plugin_key,
            plugin_version=plugin_version,
            available_tiers=available_tiers,
            items=items,
        )


        model_gateway_provider_capabilities.additional_properties = d
        return model_gateway_provider_capabilities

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
