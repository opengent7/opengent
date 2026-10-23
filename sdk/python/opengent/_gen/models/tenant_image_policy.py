from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tenant_image_policy_scan_block_severity import (
    TenantImagePolicyScanBlockSeverity,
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
     """

    require_project_approval: bool
    scan_block_severity: TenantImagePolicyScanBlockSeverity
    scan_block_unfixed: bool
    allow_scan_waiver: bool





    def to_dict(self) -> dict[str, Any]:
        require_project_approval = self.require_project_approval

        scan_block_severity = self.scan_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed

        allow_scan_waiver = self.allow_scan_waiver


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "require_project_approval": require_project_approval,
            "scan_block_severity": scan_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
            "allow_scan_waiver": allow_scan_waiver,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        require_project_approval = d.pop("require_project_approval")

        scan_block_severity = TenantImagePolicyScanBlockSeverity(d.pop("scan_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        allow_scan_waiver = d.pop("allow_scan_waiver")

        tenant_image_policy = cls(
            require_project_approval=require_project_approval,
            scan_block_severity=scan_block_severity,
            scan_block_unfixed=scan_block_unfixed,
            allow_scan_waiver=allow_scan_waiver,
        )

        return tenant_image_policy

