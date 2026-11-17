from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_gateway_settings_effort_rounding import (
    ModelGatewaySettingsEffortRounding,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewaySettings")



@_attrs_define
class ModelGatewaySettings:
    """ 模型网关的平台设置（D-084）。

        Example:
            {'new_tenant_allow_model_virtual_keys': False, 'personal_tokens_manage_model_keys': False,
                'audit_virtual_key_requests': False, 'effort_rounding': 'up'}

        Attributes:
            new_tenant_allow_model_virtual_keys (bool): 新建租户时安全策略 `allow_model_virtual_keys` 的初值（第 148 项，默认
                false）。只在创建租户（含自助注册）时写入，不改变已有租户。
            personal_tokens_manage_model_keys (bool): 个人 API Token 能否签发、轮换与吊销模型 API Key（第 150 项，默认 false：只能以登录会话或服务账号 Key
                操作，避免长期的个人
                Token 派生模型凭据）。
            audit_virtual_key_requests (bool): 为每个经虚拟 Key 认证成功的推理请求写一条审计 `modelVirtualKeyRequest`（第 152 项，默认
                false：成功请求只记账本）。参数只有
                项目与绑定实例，不含令牌、哈希、提示词与正文；开启时审计写不进去的请求以 `503` 结束。审计表会随请求量增长。
            effort_rounding (ModelGatewaySettingsEffortRounding): 推理强度的默认取舍方向（第 155
                项）：上游模型家族不接受客户端的取值、两个最近的取值距离相同时，`up`（默认）取较高的，`down`
                取较低的。连接可以用 `effort_rounding` 覆盖。
     """

    new_tenant_allow_model_virtual_keys: bool
    personal_tokens_manage_model_keys: bool
    audit_virtual_key_requests: bool
    effort_rounding: ModelGatewaySettingsEffortRounding
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        new_tenant_allow_model_virtual_keys = self.new_tenant_allow_model_virtual_keys

        personal_tokens_manage_model_keys = self.personal_tokens_manage_model_keys

        audit_virtual_key_requests = self.audit_virtual_key_requests

        effort_rounding = self.effort_rounding.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "new_tenant_allow_model_virtual_keys": new_tenant_allow_model_virtual_keys,
            "personal_tokens_manage_model_keys": personal_tokens_manage_model_keys,
            "audit_virtual_key_requests": audit_virtual_key_requests,
            "effort_rounding": effort_rounding,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        new_tenant_allow_model_virtual_keys = d.pop("new_tenant_allow_model_virtual_keys")

        personal_tokens_manage_model_keys = d.pop("personal_tokens_manage_model_keys")

        audit_virtual_key_requests = d.pop("audit_virtual_key_requests")

        effort_rounding = ModelGatewaySettingsEffortRounding(d.pop("effort_rounding"))




        model_gateway_settings = cls(
            new_tenant_allow_model_virtual_keys=new_tenant_allow_model_virtual_keys,
            personal_tokens_manage_model_keys=personal_tokens_manage_model_keys,
            audit_virtual_key_requests=audit_virtual_key_requests,
            effort_rounding=effort_rounding,
        )


        model_gateway_settings.additional_properties = d
        return model_gateway_settings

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
