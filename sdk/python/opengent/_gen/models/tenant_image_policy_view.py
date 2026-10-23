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

from ..models.tenant_image_policy_view_scan_block_severity import (
  TenantImagePolicyViewScanBlockSeverity,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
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
     """

    require_project_approval: bool
    scan_block_severity: TenantImagePolicyViewScanBlockSeverity
    scan_block_unfixed: bool
    allow_scan_waiver: bool
    effective: 'ScanPolicy'
    platform_floor: 'ScanPolicy'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.scan_policy import ScanPolicy
        require_project_approval = self.require_project_approval

        scan_block_severity = self.scan_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed

        allow_scan_waiver = self.allow_scan_waiver

        effective = self.effective.to_dict()

        platform_floor = self.platform_floor.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "require_project_approval": require_project_approval,
            "scan_block_severity": scan_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
            "allow_scan_waiver": allow_scan_waiver,
            "effective": effective,
            "platform_floor": platform_floor,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.scan_policy import ScanPolicy
        d = dict(src_dict)
        require_project_approval = d.pop("require_project_approval")

        scan_block_severity = TenantImagePolicyViewScanBlockSeverity(d.pop("scan_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        allow_scan_waiver = d.pop("allow_scan_waiver")

        effective = ScanPolicy.from_dict(d.pop("effective"))




        platform_floor = ScanPolicy.from_dict(d.pop("platform_floor"))




        tenant_image_policy_view = cls(
            require_project_approval=require_project_approval,
            scan_block_severity=scan_block_severity,
            scan_block_unfixed=scan_block_unfixed,
            allow_scan_waiver=allow_scan_waiver,
            effective=effective,
            platform_floor=platform_floor,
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
