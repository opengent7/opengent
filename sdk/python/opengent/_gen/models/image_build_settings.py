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

from ..models.image_build_settings_platforms_item import ImageBuildSettingsPlatformsItem
from ..models.image_build_settings_scan_min_block_severity import (
  ImageBuildSettingsScanMinBlockSeverity,
)
from ..models.image_build_settings_super_admin_tenant_image_access import (
  ImageBuildSettingsSuperAdminTenantImageAccess,
)
from ..models.image_build_settings_verification_min_mode import (
  ImageBuildSettingsVerificationMinMode,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.node_image_gc_settings import NodeImageGCSettings





T = TypeVar("T", bound="ImageBuildSettings")



@_attrs_define
class ImageBuildSettings:
    """ 
        Attributes:
            max_concurrent_per_tenant (int):
            build_timeout_minutes (int):
            total_timeout_minutes (int):
            cpu_cores (int):
            memory_gib (int):
            disk_gib (int):
            max_added_gib (int):
            log_mib (int):
            log_retention_days (int):
            platforms (list[ImageBuildSettingsPlatformsItem]):
            allow_scan_waiver (bool): 平台下限：为 false 时任何租户都不能豁免扫描阻断
            scan_min_block_severity (ImageBuildSettingsScanMinBlockSeverity): 平台下限：租户的阻断阈值不能高于它（NONE 表示允许租户不阻断）
            scan_block_unfixed (bool): 平台下限：为 true 时所有租户都阻断没有修复版本的漏洞
            verification_min_mode (Union[Unset, ImageBuildSettingsVerificationMinMode]): 平台下限：租户在线验证频率不能比它宽松（默认
                `first_build_per_revision`；`never` 允许租户关闭在线验证）
            allow_blocked_runtime_stay (Union[Unset, bool]): 平台下限：是否允许租户选择 Runtime 被拉黑时保留原版本（`stay`，默认 false）
            blocked_runtime_max_grace_hours (Union[Unset, int]): 平台下限：租户回退等待时长的上限（小时，默认 24）
            super_admin_tenant_image_access (Union[Unset, ImageBuildSettingsSuperAdminTenantImageAccess]):
                超级管理员在租户视图中对自定义镜像的权限（默认 `full`：与租户管理员相同；`read_only` 时服务端拒绝其自定义镜像与租户镜像
                策略的写操作，本身是该租户管理员的超级管理员不受影响，第 64 项）
            audit_registry_tokens (Union[Unset, bool]): 是否逐次审计平台仓库令牌的签发（默认 false：只写 Debug 日志，第 57 项）
            notify_existing_k8s_warnings (Union[Unset, bool]): 构建服务从关闭变为开启时，对已存在的 K8s 凭据告警 `custom_image_pull_secret`
                补发一次通知（默认 false，第 88 项）
            node_image_gc (Union[Unset, NodeImageGCSettings]): 节点侧镜像回收阈值（第 78 项），经隧道下发到 Docker / SSH 节点，下一轮回收（每小时）生效
     """

    max_concurrent_per_tenant: int
    build_timeout_minutes: int
    total_timeout_minutes: int
    cpu_cores: int
    memory_gib: int
    disk_gib: int
    max_added_gib: int
    log_mib: int
    log_retention_days: int
    platforms: list[ImageBuildSettingsPlatformsItem]
    allow_scan_waiver: bool
    scan_min_block_severity: ImageBuildSettingsScanMinBlockSeverity
    scan_block_unfixed: bool
    verification_min_mode: Union[Unset, ImageBuildSettingsVerificationMinMode] = UNSET
    allow_blocked_runtime_stay: Union[Unset, bool] = UNSET
    blocked_runtime_max_grace_hours: Union[Unset, int] = UNSET
    super_admin_tenant_image_access: Union[Unset, ImageBuildSettingsSuperAdminTenantImageAccess] = UNSET
    audit_registry_tokens: Union[Unset, bool] = UNSET
    notify_existing_k8s_warnings: Union[Unset, bool] = UNSET
    node_image_gc: Union[Unset, 'NodeImageGCSettings'] = UNSET





    def to_dict(self) -> dict[str, Any]:
        from ..models.node_image_gc_settings import NodeImageGCSettings
        max_concurrent_per_tenant = self.max_concurrent_per_tenant

        build_timeout_minutes = self.build_timeout_minutes

        total_timeout_minutes = self.total_timeout_minutes

        cpu_cores = self.cpu_cores

        memory_gib = self.memory_gib

        disk_gib = self.disk_gib

        max_added_gib = self.max_added_gib

        log_mib = self.log_mib

        log_retention_days = self.log_retention_days

        platforms = []
        for platforms_item_data in self.platforms:
            platforms_item = platforms_item_data.value
            platforms.append(platforms_item)



        allow_scan_waiver = self.allow_scan_waiver

        scan_min_block_severity = self.scan_min_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed

        verification_min_mode: Union[Unset, str] = UNSET
        if not isinstance(self.verification_min_mode, Unset):
            verification_min_mode = self.verification_min_mode.value


        allow_blocked_runtime_stay = self.allow_blocked_runtime_stay

        blocked_runtime_max_grace_hours = self.blocked_runtime_max_grace_hours

        super_admin_tenant_image_access: Union[Unset, str] = UNSET
        if not isinstance(self.super_admin_tenant_image_access, Unset):
            super_admin_tenant_image_access = self.super_admin_tenant_image_access.value


        audit_registry_tokens = self.audit_registry_tokens

        notify_existing_k8s_warnings = self.notify_existing_k8s_warnings

        node_image_gc: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.node_image_gc, Unset):
            node_image_gc = self.node_image_gc.to_dict()


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "max_concurrent_per_tenant": max_concurrent_per_tenant,
            "build_timeout_minutes": build_timeout_minutes,
            "total_timeout_minutes": total_timeout_minutes,
            "cpu_cores": cpu_cores,
            "memory_gib": memory_gib,
            "disk_gib": disk_gib,
            "max_added_gib": max_added_gib,
            "log_mib": log_mib,
            "log_retention_days": log_retention_days,
            "platforms": platforms,
            "allow_scan_waiver": allow_scan_waiver,
            "scan_min_block_severity": scan_min_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
        })
        if verification_min_mode is not UNSET:
            field_dict["verification_min_mode"] = verification_min_mode
        if allow_blocked_runtime_stay is not UNSET:
            field_dict["allow_blocked_runtime_stay"] = allow_blocked_runtime_stay
        if blocked_runtime_max_grace_hours is not UNSET:
            field_dict["blocked_runtime_max_grace_hours"] = blocked_runtime_max_grace_hours
        if super_admin_tenant_image_access is not UNSET:
            field_dict["super_admin_tenant_image_access"] = super_admin_tenant_image_access
        if audit_registry_tokens is not UNSET:
            field_dict["audit_registry_tokens"] = audit_registry_tokens
        if notify_existing_k8s_warnings is not UNSET:
            field_dict["notify_existing_k8s_warnings"] = notify_existing_k8s_warnings
        if node_image_gc is not UNSET:
            field_dict["node_image_gc"] = node_image_gc

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.node_image_gc_settings import NodeImageGCSettings
        d = dict(src_dict)
        max_concurrent_per_tenant = d.pop("max_concurrent_per_tenant")

        build_timeout_minutes = d.pop("build_timeout_minutes")

        total_timeout_minutes = d.pop("total_timeout_minutes")

        cpu_cores = d.pop("cpu_cores")

        memory_gib = d.pop("memory_gib")

        disk_gib = d.pop("disk_gib")

        max_added_gib = d.pop("max_added_gib")

        log_mib = d.pop("log_mib")

        log_retention_days = d.pop("log_retention_days")

        platforms = []
        _platforms = d.pop("platforms")
        for platforms_item_data in (_platforms):
            platforms_item = ImageBuildSettingsPlatformsItem(platforms_item_data)



            platforms.append(platforms_item)


        allow_scan_waiver = d.pop("allow_scan_waiver")

        scan_min_block_severity = ImageBuildSettingsScanMinBlockSeverity(d.pop("scan_min_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        _verification_min_mode = d.pop("verification_min_mode", UNSET)
        verification_min_mode: Union[Unset, ImageBuildSettingsVerificationMinMode]
        if isinstance(_verification_min_mode,  Unset):
            verification_min_mode = UNSET
        else:
            verification_min_mode = ImageBuildSettingsVerificationMinMode(_verification_min_mode)




        allow_blocked_runtime_stay = d.pop("allow_blocked_runtime_stay", UNSET)

        blocked_runtime_max_grace_hours = d.pop("blocked_runtime_max_grace_hours", UNSET)

        _super_admin_tenant_image_access = d.pop("super_admin_tenant_image_access", UNSET)
        super_admin_tenant_image_access: Union[Unset, ImageBuildSettingsSuperAdminTenantImageAccess]
        if isinstance(_super_admin_tenant_image_access,  Unset):
            super_admin_tenant_image_access = UNSET
        else:
            super_admin_tenant_image_access = ImageBuildSettingsSuperAdminTenantImageAccess(_super_admin_tenant_image_access)




        audit_registry_tokens = d.pop("audit_registry_tokens", UNSET)

        notify_existing_k8s_warnings = d.pop("notify_existing_k8s_warnings", UNSET)

        _node_image_gc = d.pop("node_image_gc", UNSET)
        node_image_gc: Union[Unset, NodeImageGCSettings]
        if isinstance(_node_image_gc,  Unset):
            node_image_gc = UNSET
        else:
            node_image_gc = NodeImageGCSettings.from_dict(_node_image_gc)




        image_build_settings = cls(
            max_concurrent_per_tenant=max_concurrent_per_tenant,
            build_timeout_minutes=build_timeout_minutes,
            total_timeout_minutes=total_timeout_minutes,
            cpu_cores=cpu_cores,
            memory_gib=memory_gib,
            disk_gib=disk_gib,
            max_added_gib=max_added_gib,
            log_mib=log_mib,
            log_retention_days=log_retention_days,
            platforms=platforms,
            allow_scan_waiver=allow_scan_waiver,
            scan_min_block_severity=scan_min_block_severity,
            scan_block_unfixed=scan_block_unfixed,
            verification_min_mode=verification_min_mode,
            allow_blocked_runtime_stay=allow_blocked_runtime_stay,
            blocked_runtime_max_grace_hours=blocked_runtime_max_grace_hours,
            super_admin_tenant_image_access=super_admin_tenant_image_access,
            audit_registry_tokens=audit_registry_tokens,
            notify_existing_k8s_warnings=notify_existing_k8s_warnings,
            node_image_gc=node_image_gc,
        )

        return image_build_settings

