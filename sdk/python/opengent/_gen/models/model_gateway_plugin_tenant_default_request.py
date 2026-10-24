from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_gateway_plugin_tenant_default_request_tenant_default_status import (
    ModelGatewayPluginTenantDefaultRequestTenantDefaultStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPluginTenantDefaultRequest")



@_attrs_define
class ModelGatewayPluginTenantDefaultRequest:
    """ 
        Attributes:
            tenant_default_status (ModelGatewayPluginTenantDefaultRequestTenantDefaultStatus):
     """

    tenant_default_status: ModelGatewayPluginTenantDefaultRequestTenantDefaultStatus
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        tenant_default_status = self.tenant_default_status.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant_default_status": tenant_default_status,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tenant_default_status = ModelGatewayPluginTenantDefaultRequestTenantDefaultStatus(d.pop("tenant_default_status"))




        model_gateway_plugin_tenant_default_request = cls(
            tenant_default_status=tenant_default_status,
        )


        model_gateway_plugin_tenant_default_request.additional_properties = d
        return model_gateway_plugin_tenant_default_request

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
