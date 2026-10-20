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
     """

    min_sandbox_level: TenantSecurityPolicyMinSandboxLevel
    allow_member_capabilities: bool
    allow_direct_model_keys: Union[Unset, bool] = UNSET
    break_glass_approval: Union[Unset, TenantSecurityPolicyBreakGlassApproval] = UNSET
    allow_mcp_endpoint: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        min_sandbox_level = self.min_sandbox_level.value

        allow_member_capabilities = self.allow_member_capabilities

        allow_direct_model_keys = self.allow_direct_model_keys

        break_glass_approval: Union[Unset, str] = UNSET
        if not isinstance(self.break_glass_approval, Unset):
            break_glass_approval = self.break_glass_approval.value


        allow_mcp_endpoint = self.allow_mcp_endpoint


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

        tenant_security_policy = cls(
            min_sandbox_level=min_sandbox_level,
            allow_member_capabilities=allow_member_capabilities,
            allow_direct_model_keys=allow_direct_model_keys,
            break_glass_approval=break_glass_approval,
            allow_mcp_endpoint=allow_mcp_endpoint,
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
