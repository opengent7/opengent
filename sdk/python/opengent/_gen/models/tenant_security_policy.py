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

from ..models.tenant_security_policy_break_glass_approval import (
    TenantSecurityPolicyBreakGlassApproval,
)
from ..models.tenant_security_policy_min_sandbox_level import (
    TenantSecurityPolicyMinSandboxLevel,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantSecurityPolicy")



@_attrs_define
class TenantSecurityPolicy:
    """ 
        Attributes:
            min_sandbox_level (TenantSecurityPolicyMinSandboxLevel):
            allow_member_capabilities (bool): 是否允许成员在实例内自行添加 Skill / MCP（需求文档 §9.8）
            allow_direct_model_keys (Union[Unset, bool]): 是否允许模型供应商以"直接注入"方式使用 Key（需求文档 §6.5，D-057）；省略时为
                true。关闭时本租户不能存在直接注入的
                供应商（否则 `INVALID_STATE`，`details.model_provider_ids` 列出它们），实例只经凭据代换使用模型。
            break_glass_approval (Union[Unset, TenantSecurityPolicyBreakGlassApproval]): 受控访问的审批方式（需求文档
                §7.3）：`notify`（默认）申请后立即生效并通知实例所有者；`owner_approval` 需所有者在
                30 分钟内批准，超时自动拒绝。
            allow_mcp_endpoint (Union[Unset, bool]): 是否允许实例所有者把实例作为 MCP 端点供外部 Agent 使用（M6 M，D-073），默认
                false；省略时保持当前值。变更通知租户全体
                成员。开启后新启动的实例才注册 `/mcp`（运行中的实例重启后生效）。
            instance_model_gateway (Union[Unset, bool]): 是否让实例内的 Agent 经模型网关使用本租户已发布的路由组（M6 L），默认 false；省略时保持当前值。部署也要开启模型网关
                （`model_gateway.enabled`）才生效。开启后实例启动时按 Agent 的协议（Claude Code 为 Anthropic Messages，Codex 为
                OpenAI Responses，Qwen Code 为 OpenAI Chat）判断：实例所在项目有可用的已发布路由组时，该 Agent 改走模型网关（模型
                列表为这些路由组的模型名，实例内只有占位凭据），没有可用路由组时不下发模型并写 `instance.warning`（`code=no_model_route`）。
                部署未开启模型网关或 Runtime 不支持时同样不下发模型；不会回退到模型供应商，也不会解密其 Key。运行中的实例重启后生效。
            allow_model_virtual_keys (Union[Unset, bool]): 是否允许成员与服务账号签发模型网关虚拟 Key（P1，实例外调用方），默认 false；省略时保持当前值。关闭时不能签发与轮换，
                已签发的 Key 在网关被拒绝（保留，重新开启后恢复，过期与吊销的除外）。
            model_virtual_key_max_ttl_days (Union[Unset, int]): 虚拟 Key 有效期的上限（天），默认 90；省略时保持当前值。只约束之后的签发与轮换。
     """

    min_sandbox_level: TenantSecurityPolicyMinSandboxLevel
    allow_member_capabilities: bool
    allow_direct_model_keys: Union[Unset, bool] = UNSET
    break_glass_approval: Union[Unset, TenantSecurityPolicyBreakGlassApproval] = UNSET
    allow_mcp_endpoint: Union[Unset, bool] = UNSET
    instance_model_gateway: Union[Unset, bool] = UNSET
    allow_model_virtual_keys: Union[Unset, bool] = UNSET
    model_virtual_key_max_ttl_days: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        min_sandbox_level = self.min_sandbox_level.value

        allow_member_capabilities = self.allow_member_capabilities

        allow_direct_model_keys = self.allow_direct_model_keys

        break_glass_approval: Union[Unset, str] = UNSET
        if not isinstance(self.break_glass_approval, Unset):
            break_glass_approval = self.break_glass_approval.value


        allow_mcp_endpoint = self.allow_mcp_endpoint

        instance_model_gateway = self.instance_model_gateway

        allow_model_virtual_keys = self.allow_model_virtual_keys

        model_virtual_key_max_ttl_days = self.model_virtual_key_max_ttl_days


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "min_sandbox_level": min_sandbox_level,
            "allow_member_capabilities": allow_member_capabilities,
        })
        if allow_direct_model_keys is not UNSET:
            field_dict["allow_direct_model_keys"] = allow_direct_model_keys
        if break_glass_approval is not UNSET:
            field_dict["break_glass_approval"] = break_glass_approval
        if allow_mcp_endpoint is not UNSET:
            field_dict["allow_mcp_endpoint"] = allow_mcp_endpoint
        if instance_model_gateway is not UNSET:
            field_dict["instance_model_gateway"] = instance_model_gateway
        if allow_model_virtual_keys is not UNSET:
            field_dict["allow_model_virtual_keys"] = allow_model_virtual_keys
        if model_virtual_key_max_ttl_days is not UNSET:
            field_dict["model_virtual_key_max_ttl_days"] = model_virtual_key_max_ttl_days

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        min_sandbox_level = TenantSecurityPolicyMinSandboxLevel(d.pop("min_sandbox_level"))




        allow_member_capabilities = d.pop("allow_member_capabilities")

        allow_direct_model_keys = d.pop("allow_direct_model_keys", UNSET)

        _break_glass_approval = d.pop("break_glass_approval", UNSET)
        break_glass_approval: Union[Unset, TenantSecurityPolicyBreakGlassApproval]
        if isinstance(_break_glass_approval,  Unset):
            break_glass_approval = UNSET
        else:
            break_glass_approval = TenantSecurityPolicyBreakGlassApproval(_break_glass_approval)




        allow_mcp_endpoint = d.pop("allow_mcp_endpoint", UNSET)

        instance_model_gateway = d.pop("instance_model_gateway", UNSET)

        allow_model_virtual_keys = d.pop("allow_model_virtual_keys", UNSET)

        model_virtual_key_max_ttl_days = d.pop("model_virtual_key_max_ttl_days", UNSET)

        tenant_security_policy = cls(
            min_sandbox_level=min_sandbox_level,
            allow_member_capabilities=allow_member_capabilities,
            allow_direct_model_keys=allow_direct_model_keys,
            break_glass_approval=break_glass_approval,
            allow_mcp_endpoint=allow_mcp_endpoint,
            instance_model_gateway=instance_model_gateway,
            allow_model_virtual_keys=allow_model_virtual_keys,
            model_virtual_key_max_ttl_days=model_virtual_key_max_ttl_days,
        )


        tenant_security_policy.additional_properties = d
        return tenant_security_policy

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
