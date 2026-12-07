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

from ..models.tenant_image_policy_blocked_runtime_action import (
    TenantImagePolicyBlockedRuntimeAction,
)
from ..models.tenant_image_policy_revision_rollout import (
    TenantImagePolicyRevisionRollout,
)
from ..models.tenant_image_policy_scan_block_severity import (
    TenantImagePolicyScanBlockSeverity,
)
from ..models.tenant_image_policy_secret_scan_scope import (
    TenantImagePolicySecretScanScope,
)
from ..models.tenant_image_policy_upgrade_when_image_not_ready import (
    TenantImagePolicyUpgradeWhenImageNotReady,
)
from ..models.tenant_image_policy_verification_mode import (
    TenantImagePolicyVerificationMode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantImagePolicy")



@_attrs_define
class TenantImagePolicy:
    """ 
        Attributes:
            require_project_approval (bool): 项目自用镜像的修订需要租户管理员审批（默认 true）
            scan_block_severity (TenantImagePolicyScanBlockSeverity): 新增层中达到该严重级别的漏洞阻断（默认 CRITICAL）
            scan_block_unfixed (bool): 没有修复版本的漏洞也阻断（默认 false：只阻断有修复版本的）
            allow_scan_waiver (bool): 允许租户管理员带原因豁免扫描阻断（默认 true）
            build_before_approval (Union[Unset, bool]): 待审批的项目自用镜像修订能否先构建（默认 true，供审批人查看构建与扫描结果；false 时批准后才能构建，第 50 项）
            secret_scan_scope (Union[Unset, TenantImagePolicySecretScanScope]): 规范中疑似密钥检测的范围（默认
                `files_env_run`：文件内容、环境变量值与构建命令；`files_only` 只检测文件内容，第 52 项）
            verification_mode (Union[Unset, TenantImagePolicyVerificationMode]): 在线验证的频率（默认
                `first_build_per_revision`：每个修订的首个构建；`every_build` 包括自动重建与重新扫描；`never`
                不做在线验证，第 42 项）。不能比平台下限 `verification_min_mode` 宽松。
            require_tenant_image_verification (Union[Unset, bool]): 租户公用镜像没有设置验证项目时是否拒绝需要在线验证的构建（默认 false：跳过在线验证；true 时构建以
                `VERIFICATION_NOT_CONFIGURED` 被拒绝，修订不能发布，第 65 项）
            blocked_runtime_action (Union[Unset, TenantImagePolicyBlockedRuntimeAction]): Runtime 被拉黑而自定义镜像在推荐版本上没有可用构建时（默认
                `fallback`：回退到推荐版本的标准镜像；`stay` 保留在被拉黑
                的版本上直到镜像修好，只有平台允许时可选，第 41 项）
            blocked_runtime_grace_hours (Union[Unset, int]): 回退前等待推荐版本构建就绪的小时数（默认 24，不超过平台上限
                `blocked_runtime_max_grace_hours`；构建失败时立即回退）
            upgrade_when_image_not_ready (Union[Unset, TenantImagePolicyUpgradeWhenImageNotReady]): `:upgrade`
                时镜像在目标版本上没有可用构建（默认 `error`：返回 `IMAGE_NOT_READY`；`wait` 记为待生效并排队构建，构建就绪
                后在下次启动时生效，第 76 项）
            revision_rollout (Union[Unset, TenantImagePolicyRevisionRollout]): 发布新修订后使用该镜像的实例何时换到新构建（默认
                `on_next_start`；`when_idle` 运行中的实例空闲时重启生效，第 78 项）
     """

    require_project_approval: bool
    scan_block_severity: TenantImagePolicyScanBlockSeverity
    scan_block_unfixed: bool
    allow_scan_waiver: bool
    build_before_approval: Union[Unset, bool] = UNSET
    secret_scan_scope: Union[Unset, TenantImagePolicySecretScanScope] = UNSET
    verification_mode: Union[Unset, TenantImagePolicyVerificationMode] = UNSET
    require_tenant_image_verification: Union[Unset, bool] = UNSET
    blocked_runtime_action: Union[Unset, TenantImagePolicyBlockedRuntimeAction] = UNSET
    blocked_runtime_grace_hours: Union[Unset, int] = UNSET
    upgrade_when_image_not_ready: Union[Unset, TenantImagePolicyUpgradeWhenImageNotReady] = UNSET
    revision_rollout: Union[Unset, TenantImagePolicyRevisionRollout] = UNSET





    def to_dict(self) -> dict[str, Any]:
        require_project_approval = self.require_project_approval

        scan_block_severity = self.scan_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed

        allow_scan_waiver = self.allow_scan_waiver

        build_before_approval = self.build_before_approval

        secret_scan_scope: Union[Unset, str] = UNSET
        if not isinstance(self.secret_scan_scope, Unset):
            secret_scan_scope = self.secret_scan_scope.value


        verification_mode: Union[Unset, str] = UNSET
        if not isinstance(self.verification_mode, Unset):
            verification_mode = self.verification_mode.value


        require_tenant_image_verification = self.require_tenant_image_verification

        blocked_runtime_action: Union[Unset, str] = UNSET
        if not isinstance(self.blocked_runtime_action, Unset):
            blocked_runtime_action = self.blocked_runtime_action.value


        blocked_runtime_grace_hours = self.blocked_runtime_grace_hours

        upgrade_when_image_not_ready: Union[Unset, str] = UNSET
        if not isinstance(self.upgrade_when_image_not_ready, Unset):
            upgrade_when_image_not_ready = self.upgrade_when_image_not_ready.value


        revision_rollout: Union[Unset, str] = UNSET
        if not isinstance(self.revision_rollout, Unset):
            revision_rollout = self.revision_rollout.value



        field_dict: dict[str, Any] = {}

        field_dict.update({
            "require_project_approval": require_project_approval,
            "scan_block_severity": scan_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
            "allow_scan_waiver": allow_scan_waiver,
        })
        if build_before_approval is not UNSET:
            field_dict["build_before_approval"] = build_before_approval
        if secret_scan_scope is not UNSET:
            field_dict["secret_scan_scope"] = secret_scan_scope
        if verification_mode is not UNSET:
            field_dict["verification_mode"] = verification_mode
        if require_tenant_image_verification is not UNSET:
            field_dict["require_tenant_image_verification"] = require_tenant_image_verification
        if blocked_runtime_action is not UNSET:
            field_dict["blocked_runtime_action"] = blocked_runtime_action
        if blocked_runtime_grace_hours is not UNSET:
            field_dict["blocked_runtime_grace_hours"] = blocked_runtime_grace_hours
        if upgrade_when_image_not_ready is not UNSET:
            field_dict["upgrade_when_image_not_ready"] = upgrade_when_image_not_ready
        if revision_rollout is not UNSET:
            field_dict["revision_rollout"] = revision_rollout

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        require_project_approval = d.pop("require_project_approval")

        scan_block_severity = TenantImagePolicyScanBlockSeverity(d.pop("scan_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        allow_scan_waiver = d.pop("allow_scan_waiver")

        build_before_approval = d.pop("build_before_approval", UNSET)

        _secret_scan_scope = d.pop("secret_scan_scope", UNSET)
        secret_scan_scope: Union[Unset, TenantImagePolicySecretScanScope]
        if isinstance(_secret_scan_scope,  Unset):
            secret_scan_scope = UNSET
        else:
            secret_scan_scope = TenantImagePolicySecretScanScope(_secret_scan_scope)




        _verification_mode = d.pop("verification_mode", UNSET)
        verification_mode: Union[Unset, TenantImagePolicyVerificationMode]
        if isinstance(_verification_mode,  Unset):
            verification_mode = UNSET
        else:
            verification_mode = TenantImagePolicyVerificationMode(_verification_mode)




        require_tenant_image_verification = d.pop("require_tenant_image_verification", UNSET)

        _blocked_runtime_action = d.pop("blocked_runtime_action", UNSET)
        blocked_runtime_action: Union[Unset, TenantImagePolicyBlockedRuntimeAction]
        if isinstance(_blocked_runtime_action,  Unset):
            blocked_runtime_action = UNSET
        else:
            blocked_runtime_action = TenantImagePolicyBlockedRuntimeAction(_blocked_runtime_action)




        blocked_runtime_grace_hours = d.pop("blocked_runtime_grace_hours", UNSET)

        _upgrade_when_image_not_ready = d.pop("upgrade_when_image_not_ready", UNSET)
        upgrade_when_image_not_ready: Union[Unset, TenantImagePolicyUpgradeWhenImageNotReady]
        if isinstance(_upgrade_when_image_not_ready,  Unset):
            upgrade_when_image_not_ready = UNSET
        else:
            upgrade_when_image_not_ready = TenantImagePolicyUpgradeWhenImageNotReady(_upgrade_when_image_not_ready)




        _revision_rollout = d.pop("revision_rollout", UNSET)
        revision_rollout: Union[Unset, TenantImagePolicyRevisionRollout]
        if isinstance(_revision_rollout,  Unset):
            revision_rollout = UNSET
        else:
            revision_rollout = TenantImagePolicyRevisionRollout(_revision_rollout)




        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        tenant_image_policy = cls(
            require_project_approval=require_project_approval,
            scan_block_severity=scan_block_severity,
            scan_block_unfixed=scan_block_unfixed,
            allow_scan_waiver=allow_scan_waiver,
            build_before_approval=build_before_approval,
            secret_scan_scope=secret_scan_scope,
            verification_mode=verification_mode,
            require_tenant_image_verification=require_tenant_image_verification,
            blocked_runtime_action=blocked_runtime_action,
            blocked_runtime_grace_hours=blocked_runtime_grace_hours,
            upgrade_when_image_not_ready=upgrade_when_image_not_ready,
            revision_rollout=revision_rollout,
        )

        return tenant_image_policy

