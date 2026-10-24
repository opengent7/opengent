from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_gateway_management_tier import ModelGatewayManagementTier
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPluginManifestCapabilityTiers")



@_attrs_define
class ModelGatewayPluginManifestCapabilityTiers:
    """ 外部 connector 每项管理能力需要的级别（plan §6.1.1）；不在其中的管理能力该后端不提供

     """

    additional_properties: dict[str, ModelGatewayManagementTier] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        
        field_dict: dict[str, Any] = {}
        for prop_name, prop in self.additional_properties.items():
            field_dict[prop_name] = prop.value


        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        model_gateway_plugin_manifest_capability_tiers = cls(
        )


        additional_properties = {}
        for prop_name, prop_dict in d.items():
            additional_property = ModelGatewayManagementTier(prop_dict)



            additional_properties[prop_name] = additional_property

        model_gateway_plugin_manifest_capability_tiers.additional_properties = additional_properties
        return model_gateway_plugin_manifest_capability_tiers

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> ModelGatewayManagementTier:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: ModelGatewayManagementTier) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
