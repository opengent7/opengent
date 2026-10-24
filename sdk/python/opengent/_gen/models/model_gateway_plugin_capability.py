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

from ..models.model_gateway_plugin_capability_reason import (
    ModelGatewayPluginCapabilityReason,
)
from ..models.model_gateway_plugin_capability_status import (
    ModelGatewayPluginCapabilityStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPluginCapability")



@_attrs_define
class ModelGatewayPluginCapability:
    """ 一项能力对本租户的有效状态。

        Attributes:
            capability (str):
            status (ModelGatewayPluginCapabilityStatus):
            reason (Union[Unset, ModelGatewayPluginCapabilityReason]): `unsupported`
                的原因：锁定版本上未验证、本租户未启用、平台禁止、本进程启动时摘要不一致（D-084 第 92 项）
     """

    capability: str
    status: ModelGatewayPluginCapabilityStatus
    reason: Union[Unset, ModelGatewayPluginCapabilityReason] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability = self.capability

        status = self.status.value

        reason: Union[Unset, str] = UNSET
        if not isinstance(self.reason, Unset):
            reason = self.reason.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability": capability,
            "status": status,
        })
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability = d.pop("capability")

        status = ModelGatewayPluginCapabilityStatus(d.pop("status"))




        _reason = d.pop("reason", UNSET)
        reason: Union[Unset, ModelGatewayPluginCapabilityReason]
        if isinstance(_reason,  Unset):
            reason = UNSET
        else:
            reason = ModelGatewayPluginCapabilityReason(_reason)




        model_gateway_plugin_capability = cls(
            capability=capability,
            status=status,
            reason=reason,
        )


        model_gateway_plugin_capability.additional_properties = d
        return model_gateway_plugin_capability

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
