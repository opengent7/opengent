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

from ..models.model_gateway_management_tier import ModelGatewayManagementTier
from ..models.model_gateway_provider_capability_reason import (
    ModelGatewayProviderCapabilityReason,
)
from ..models.model_gateway_provider_capability_status import (
    ModelGatewayProviderCapabilityStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayProviderCapability")



@_attrs_define
class ModelGatewayProviderCapability:
    """ 
        Attributes:
            capability (str): 数据通道能力（`inference`、`health`、`models`）或管理能力词表中的一项
            status (ModelGatewayProviderCapabilityStatus):
            tier (Union[Unset, ModelGatewayManagementTier]): 管理级别：`inference` 推理凭据读后端的"自身"端点；`self` 后端只授予一个用户的凭据；`dedicated`
                全局管理凭据（专属后端）
            reason (Union[Unset, ModelGatewayProviderCapabilityReason]): `unsupported`
                的原因：插件在锁定版本上不提供、尚未实现或未验收、连接不具备需要的级别、管理凭据缺少能力另需的权限（New API 的
                `tokens.issue` 需要 PAT 勾选 `api_key:reveal`，级别探测确认）、本租户未启用插件、平台禁止、摘要不一致、连接已停用
     """

    capability: str
    status: ModelGatewayProviderCapabilityStatus
    tier: Union[Unset, ModelGatewayManagementTier] = UNSET
    reason: Union[Unset, ModelGatewayProviderCapabilityReason] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability = self.capability

        status = self.status.value

        tier: Union[Unset, str] = UNSET
        if not isinstance(self.tier, Unset):
            tier = self.tier.value


        reason: Union[Unset, str] = UNSET
        if not isinstance(self.reason, Unset):
            reason = self.reason.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability": capability,
            "status": status,
        })
        if tier is not UNSET:
            field_dict["tier"] = tier
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability = d.pop("capability")

        status = ModelGatewayProviderCapabilityStatus(d.pop("status"))




        _tier = d.pop("tier", UNSET)
        tier: Union[Unset, ModelGatewayManagementTier]
        if isinstance(_tier,  Unset):
            tier = UNSET
        else:
            tier = ModelGatewayManagementTier(_tier)




        _reason = d.pop("reason", UNSET)
        reason: Union[Unset, ModelGatewayProviderCapabilityReason]
        if isinstance(_reason,  Unset):
            reason = UNSET
        else:
            reason = ModelGatewayProviderCapabilityReason(_reason)




        model_gateway_provider_capability = cls(
            capability=capability,
            status=status,
            tier=tier,
            reason=reason,
        )


        model_gateway_provider_capability.additional_properties = d
        return model_gateway_provider_capability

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
