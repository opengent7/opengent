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

from ..models.tenant_agent_package_policy_cli_source import (
    TenantAgentPackagePolicyCliSource,
)
from ..models.tenant_agent_package_policy_compatible_fallback import (
    TenantAgentPackagePolicyCompatibleFallback,
)
from ..models.tenant_agent_package_policy_effective_cli_source import (
    TenantAgentPackagePolicyEffectiveCliSource,
)
from ..models.tenant_agent_package_policy_platform_cli_source import (
    TenantAgentPackagePolicyPlatformCliSource,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantAgentPackagePolicy")



@_attrs_define
class TenantAgentPackagePolicy:
    """ 租户的 Agent 制品策略（待确认第 243、249、250 项）。只读字段只在响应中出现。

        Attributes:
            cli_source (TenantAgentPackagePolicyCliSource): 覆盖平台的 Agent CLI 来源；inherit（默认）跟随平台，image / package 只在平台允许覆盖时生效
            member_version_choice (bool): 成员可以为自己的实例选择已发布的版本（默认 false）
            compatible_fallback (TenantAgentPackagePolicyCompatibleFallback): 版本不兼容时是否选用通道中兼容的最新版本；inherit（默认）跟随平台
            platform_cli_source (TenantAgentPackagePolicyPlatformCliSource):
            tenant_override_allowed (bool): 平台是否允许租户覆盖 Agent CLI 来源
            effective_cli_source (TenantAgentPackagePolicyEffectiveCliSource): 本租户实例实际使用的 Agent CLI 来源
            effective_compatible_fallback (bool):
            effective (Union[Unset, bool]): false 表示实际来源为 package 却不起作用（部署没有配置对象存储），实例使用镜像中的 CLI
     """

    cli_source: TenantAgentPackagePolicyCliSource
    member_version_choice: bool
    compatible_fallback: TenantAgentPackagePolicyCompatibleFallback
    platform_cli_source: TenantAgentPackagePolicyPlatformCliSource
    tenant_override_allowed: bool
    effective_cli_source: TenantAgentPackagePolicyEffectiveCliSource
    effective_compatible_fallback: bool
    effective: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        cli_source = self.cli_source.value

        member_version_choice = self.member_version_choice

        compatible_fallback = self.compatible_fallback.value

        platform_cli_source = self.platform_cli_source.value

        tenant_override_allowed = self.tenant_override_allowed

        effective_cli_source = self.effective_cli_source.value

        effective_compatible_fallback = self.effective_compatible_fallback

        effective = self.effective


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "cli_source": cli_source,
            "member_version_choice": member_version_choice,
            "compatible_fallback": compatible_fallback,
            "platform_cli_source": platform_cli_source,
            "tenant_override_allowed": tenant_override_allowed,
            "effective_cli_source": effective_cli_source,
            "effective_compatible_fallback": effective_compatible_fallback,
        })
        if effective is not UNSET:
            field_dict["effective"] = effective

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        cli_source = TenantAgentPackagePolicyCliSource(d.pop("cli_source"))




        member_version_choice = d.pop("member_version_choice")

        compatible_fallback = TenantAgentPackagePolicyCompatibleFallback(d.pop("compatible_fallback"))




        platform_cli_source = TenantAgentPackagePolicyPlatformCliSource(d.pop("platform_cli_source"))




        tenant_override_allowed = d.pop("tenant_override_allowed")

        effective_cli_source = TenantAgentPackagePolicyEffectiveCliSource(d.pop("effective_cli_source"))




        effective_compatible_fallback = d.pop("effective_compatible_fallback")

        effective = d.pop("effective", UNSET)

        tenant_agent_package_policy = cls(
            cli_source=cli_source,
            member_version_choice=member_version_choice,
            compatible_fallback=compatible_fallback,
            platform_cli_source=platform_cli_source,
            tenant_override_allowed=tenant_override_allowed,
            effective_cli_source=effective_cli_source,
            effective_compatible_fallback=effective_compatible_fallback,
            effective=effective,
        )


        tenant_agent_package_policy.additional_properties = d
        return tenant_agent_package_policy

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
