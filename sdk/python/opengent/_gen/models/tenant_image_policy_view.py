from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tenant_image_policy_view_blocked_runtime_action import (
  TenantImagePolicyViewBlockedRuntimeAction,
)
from ..models.tenant_image_policy_view_revision_rollout import (
  TenantImagePolicyViewRevisionRollout,
)
from ..models.tenant_image_policy_view_scan_block_severity import (
  TenantImagePolicyViewScanBlockSeverity,
)
from ..models.tenant_image_policy_view_secret_scan_scope import (
  TenantImagePolicyViewSecretScanScope,
)
from ..models.tenant_image_policy_view_upgrade_when_image_not_ready import (
  TenantImagePolicyViewUpgradeWhenImageNotReady,
)
from ..models.tenant_image_policy_view_verification_mode import (
  TenantImagePolicyViewVerificationMode,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.image_policy_switch_floor import ImagePolicySwitchFloor
  from ..models.image_policy_switches import ImagePolicySwitches
  from ..models.scan_policy import ScanPolicy





T = TypeVar("T", bound="TenantImagePolicyView")



@_attrs_define
class TenantImagePolicyView:
    """ 
        Attributes:
            require_project_approval (bool):
            scan_block_severity (TenantImagePolicyViewScanBlockSeverity):
            scan_block_unfixed (bool):
            allow_scan_waiver (bool):
            effective (ScanPolicy):
            platform_floor (ScanPolicy):
            build_before_approval (bool):
            secret_scan_scope (TenantImagePolicyViewSecretScanScope):
            verification_mode (TenantImagePolicyViewVerificationMode):
            require_tenant_image_verification (bool):
            blocked_runtime_action (TenantImagePolicyViewBlockedRuntimeAction):
            blocked_runtime_grace_hours (int):
            upgrade_when_image_not_ready (TenantImagePolicyViewUpgradeWhenImageNotReady):
            revision_rollout (TenantImagePolicyViewRevisionRollout):
            effective_switches (ImagePolicySwitches): 叠加平台下限后实际执行的在线验证频率与拉黑处理
            switch_floor (ImagePolicySwitchFloor): 平台对租户镜像开关的限制（超级管理员在镜像构建设置中设置）
     """

    require_project_approval: bool
    scan_block_severity: TenantImagePolicyViewScanBlockSeverity
    scan_block_unfixed: bool
    allow_scan_waiver: bool
    effective: 'ScanPolicy'
    platform_floor: 'ScanPolicy'
    build_before_approval: bool
    secret_scan_scope: TenantImagePolicyViewSecretScanScope
    verification_mode: TenantImagePolicyViewVerificationMode
    require_tenant_image_verification: bool
    blocked_runtime_action: TenantImagePolicyViewBlockedRuntimeAction
    blocked_runtime_grace_hours: int
    upgrade_when_image_not_ready: TenantImagePolicyViewUpgradeWhenImageNotReady
    revision_rollout: TenantImagePolicyViewRevisionRollout
    effective_switches: 'ImagePolicySwitches'
    switch_floor: 'ImagePolicySwitchFloor'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.image_policy_switch_floor import ImagePolicySwitchFloor
        from ..models.image_policy_switches import ImagePolicySwitches
        from ..models.scan_policy import ScanPolicy
        require_project_approval = self.require_project_approval

        scan_block_severity = self.scan_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed

        allow_scan_waiver = self.allow_scan_waiver

        effective = self.effective.to_dict()

        platform_floor = self.platform_floor.to_dict()

        build_before_approval = self.build_before_approval

        secret_scan_scope = self.secret_scan_scope.value

        verification_mode = self.verification_mode.value

        require_tenant_image_verification = self.require_tenant_image_verification

        blocked_runtime_action = self.blocked_runtime_action.value

        blocked_runtime_grace_hours = self.blocked_runtime_grace_hours

        upgrade_when_image_not_ready = self.upgrade_when_image_not_ready.value

        revision_rollout = self.revision_rollout.value

        effective_switches = self.effective_switches.to_dict()

        switch_floor = self.switch_floor.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "require_project_approval": require_project_approval,
            "scan_block_severity": scan_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
            "allow_scan_waiver": allow_scan_waiver,
            "effective": effective,
            "platform_floor": platform_floor,
            "build_before_approval": build_before_approval,
            "secret_scan_scope": secret_scan_scope,
            "verification_mode": verification_mode,
            "require_tenant_image_verification": require_tenant_image_verification,
            "blocked_runtime_action": blocked_runtime_action,
            "blocked_runtime_grace_hours": blocked_runtime_grace_hours,
            "upgrade_when_image_not_ready": upgrade_when_image_not_ready,
            "revision_rollout": revision_rollout,
            "effective_switches": effective_switches,
            "switch_floor": switch_floor,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.image_policy_switch_floor import ImagePolicySwitchFloor
        from ..models.image_policy_switches import ImagePolicySwitches
        from ..models.scan_policy import ScanPolicy
        d = dict(src_dict)
        require_project_approval = d.pop("require_project_approval")

        scan_block_severity = TenantImagePolicyViewScanBlockSeverity(d.pop("scan_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        allow_scan_waiver = d.pop("allow_scan_waiver")

        effective = ScanPolicy.from_dict(d.pop("effective"))




        platform_floor = ScanPolicy.from_dict(d.pop("platform_floor"))




        build_before_approval = d.pop("build_before_approval")

        secret_scan_scope = TenantImagePolicyViewSecretScanScope(d.pop("secret_scan_scope"))




        verification_mode = TenantImagePolicyViewVerificationMode(d.pop("verification_mode"))




        require_tenant_image_verification = d.pop("require_tenant_image_verification")

        blocked_runtime_action = TenantImagePolicyViewBlockedRuntimeAction(d.pop("blocked_runtime_action"))




        blocked_runtime_grace_hours = d.pop("blocked_runtime_grace_hours")

        upgrade_when_image_not_ready = TenantImagePolicyViewUpgradeWhenImageNotReady(d.pop("upgrade_when_image_not_ready"))




        revision_rollout = TenantImagePolicyViewRevisionRollout(d.pop("revision_rollout"))




        effective_switches = ImagePolicySwitches.from_dict(d.pop("effective_switches"))




        switch_floor = ImagePolicySwitchFloor.from_dict(d.pop("switch_floor"))




        tenant_image_policy_view = cls(
            require_project_approval=require_project_approval,
            scan_block_severity=scan_block_severity,
            scan_block_unfixed=scan_block_unfixed,
            allow_scan_waiver=allow_scan_waiver,
            effective=effective,
            platform_floor=platform_floor,
            build_before_approval=build_before_approval,
            secret_scan_scope=secret_scan_scope,
            verification_mode=verification_mode,
            require_tenant_image_verification=require_tenant_image_verification,
            blocked_runtime_action=blocked_runtime_action,
            blocked_runtime_grace_hours=blocked_runtime_grace_hours,
            upgrade_when_image_not_ready=upgrade_when_image_not_ready,
            revision_rollout=revision_rollout,
            effective_switches=effective_switches,
            switch_floor=switch_floor,
        )


        tenant_image_policy_view.additional_properties = d
        return tenant_image_policy_view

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
