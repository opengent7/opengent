import datetime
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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.sandbox_check_warnings_item import SandboxCheckWarningsItem
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_resource_limits import SandboxResourceLimits





T = TypeVar("T", bound="SandboxCheck")



@_attrs_define
class SandboxCheck:
    """ 
        Attributes:
            ok (bool):
            reachable (bool):
            authorized (bool):
            checked_at (datetime.datetime):
            error (Union[Unset, str]): 校验失败的原因。Daytona 驱动（M7-3）以原因代码开头：`daytona_network_tier`（组织为 Tier 1 /
                2，网络限制让沙箱连不上平台）、`daytona_api_key_permissions`、`daytona_organization_suspended`、`daytona_region`。Vercel
                驱动（M7-4）：`vercel_plan_hobby`（Hobby 每次会话最长 45 分钟，只支持 Pro /
                Enterprise）、`vercel_project_not_found`。目标开启严格账号校验（`settings.strict_account_checks`）时，账号提示
                `daytona_network_tier_unknown`、`daytona_registry_permission`、`vercel_plan_unknown` 改为以该代码开头的失败原因（同时从 `warnings`
                中移除）
            warnings (Union[Unset, list[SandboxCheckWarningsItem]]): 不影响 `ok` 的提示。`platform_entry_private`：`e2b` / `daytona`
                目标使用直连入口，而平台公布的地址是私有或保留地址（E2B 云与 Daytona
                的沙箱访问不到），应改用公网中继（`platform_entry=relay`）或为平台开放公网入口；`daytona_network_tier_unknown`：API Key 读不到 Daytona
                组织的网络分级，无法确认 Tier 3 及以上；`daytona_api_key_expiring`：Daytona API Key 将在 30
                天内到期；`daytona_registry_permission`：Daytona API Key 没有 `write:registries`，不能把平台镜像仓库登记到组织中，使用自定义镜像的实例在该目标上启动失败（`IM
                AGE_PREPARE_FAILED`），标准镜像不受影响；`vercel_plan_unknown`：读不到 Vercel team 的套餐，按 Pro
                的单实例上限处理；`vercel_token_no_expiry`：Vercel Access Token 没有设置过期时间（Token 覆盖整个 team）；`vercel_platform_ip`：平台公布的地址是
                IP，Vercel 只能按域名（SNI）放行平台地址，直连入口的实例无法启动
            limits (Union[Unset, SandboxResourceLimits]): 单个实例的资源上限（M7-1）：驱动声明与最近一次凭据校验读到的账号上限中逐项较严的一组；0
                表示不限。规格超出上限的实例不调度到该目标（失败原因 `NO_CAPACITY`，消息写明超出的项）
     """

    ok: bool
    reachable: bool
    authorized: bool
    checked_at: datetime.datetime
    error: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[SandboxCheckWarningsItem]] = UNSET
    limits: Union[Unset, 'SandboxResourceLimits'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        ok = self.ok

        reachable = self.reachable

        authorized = self.authorized

        checked_at = self.checked_at.isoformat()

        error = self.error

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        limits: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.limits, Unset):
            limits = self.limits.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "reachable": reachable,
            "authorized": authorized,
            "checked_at": checked_at,
        })
        if error is not UNSET:
            field_dict["error"] = error
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if limits is not UNSET:
            field_dict["limits"] = limits

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        d = dict(src_dict)
        ok = d.pop("ok")

        reachable = d.pop("reachable")

        authorized = d.pop("authorized")

        checked_at = isoparse(d.pop("checked_at"))




        error = d.pop("error", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = SandboxCheckWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        _limits = d.pop("limits", UNSET)
        limits: Union[Unset, SandboxResourceLimits]
        if isinstance(_limits,  Unset):
            limits = UNSET
        else:
            limits = SandboxResourceLimits.from_dict(_limits)




        sandbox_check = cls(
            ok=ok,
            reachable=reachable,
            authorized=authorized,
            checked_at=checked_at,
            error=error,
            warnings=warnings,
            limits=limits,
        )


        sandbox_check.additional_properties = d
        return sandbox_check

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
