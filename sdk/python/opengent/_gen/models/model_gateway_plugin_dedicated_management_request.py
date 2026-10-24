from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPluginDedicatedManagementRequest")



@_attrs_define
class ModelGatewayPluginDedicatedManagementRequest:
    """ 
        Attributes:
            allow_dedicated_management (bool):
     """

    allow_dedicated_management: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        allow_dedicated_management = self.allow_dedicated_management


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "allow_dedicated_management": allow_dedicated_management,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        allow_dedicated_management = d.pop("allow_dedicated_management")

        model_gateway_plugin_dedicated_management_request = cls(
            allow_dedicated_management=allow_dedicated_management,
        )


        model_gateway_plugin_dedicated_management_request.additional_properties = d
        return model_gateway_plugin_dedicated_management_request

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
