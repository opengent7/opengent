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

from ..models.model_gateway_settings_update_effort_rounding import (
    ModelGatewaySettingsUpdateEffortRounding,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewaySettingsUpdate")



@_attrs_define
class ModelGatewaySettingsUpdate:
    """ 
        Attributes:
            new_tenant_allow_model_virtual_keys (Union[Unset, bool]):
            personal_tokens_manage_model_keys (Union[Unset, bool]):
            audit_virtual_key_requests (Union[Unset, bool]):
            effort_rounding (Union[Unset, ModelGatewaySettingsUpdateEffortRounding]):
     """

    new_tenant_allow_model_virtual_keys: Union[Unset, bool] = UNSET
    personal_tokens_manage_model_keys: Union[Unset, bool] = UNSET
    audit_virtual_key_requests: Union[Unset, bool] = UNSET
    effort_rounding: Union[Unset, ModelGatewaySettingsUpdateEffortRounding] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        new_tenant_allow_model_virtual_keys = self.new_tenant_allow_model_virtual_keys

        personal_tokens_manage_model_keys = self.personal_tokens_manage_model_keys

        audit_virtual_key_requests = self.audit_virtual_key_requests

        effort_rounding: Union[Unset, str] = UNSET
        if not isinstance(self.effort_rounding, Unset):
            effort_rounding = self.effort_rounding.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if new_tenant_allow_model_virtual_keys is not UNSET:
            field_dict["new_tenant_allow_model_virtual_keys"] = new_tenant_allow_model_virtual_keys
        if personal_tokens_manage_model_keys is not UNSET:
            field_dict["personal_tokens_manage_model_keys"] = personal_tokens_manage_model_keys
        if audit_virtual_key_requests is not UNSET:
            field_dict["audit_virtual_key_requests"] = audit_virtual_key_requests
        if effort_rounding is not UNSET:
            field_dict["effort_rounding"] = effort_rounding

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        new_tenant_allow_model_virtual_keys = d.pop("new_tenant_allow_model_virtual_keys", UNSET)

        personal_tokens_manage_model_keys = d.pop("personal_tokens_manage_model_keys", UNSET)

        audit_virtual_key_requests = d.pop("audit_virtual_key_requests", UNSET)

        _effort_rounding = d.pop("effort_rounding", UNSET)
        effort_rounding: Union[Unset, ModelGatewaySettingsUpdateEffortRounding]
        if isinstance(_effort_rounding,  Unset):
            effort_rounding = UNSET
        else:
            effort_rounding = ModelGatewaySettingsUpdateEffortRounding(_effort_rounding)




        model_gateway_settings_update = cls(
            new_tenant_allow_model_virtual_keys=new_tenant_allow_model_virtual_keys,
            personal_tokens_manage_model_keys=personal_tokens_manage_model_keys,
            audit_virtual_key_requests=audit_virtual_key_requests,
            effort_rounding=effort_rounding,
        )


        model_gateway_settings_update.additional_properties = d
        return model_gateway_settings_update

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
