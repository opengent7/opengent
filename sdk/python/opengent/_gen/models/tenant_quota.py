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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.quota_limits import QuotaLimits
  from ..models.scope_quota import ScopeQuota
  from ..models.tenant_image_quota import TenantImageQuota





T = TypeVar("T", bound="TenantQuota")



@_attrs_define
class TenantQuota:
    """ 
        Attributes:
            tenant (ScopeQuota):
            member_defaults (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
                镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。
            admin_member_defaults (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
                镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。
            images (TenantImageQuota): 自定义镜像的租户配额与当前用量（plan-custom-images 5.3）。上限来自套餐与超级管理员的覆盖，省略表示不限制。
     """

    tenant: 'ScopeQuota'
    member_defaults: 'QuotaLimits'
    admin_member_defaults: 'QuotaLimits'
    images: 'TenantImageQuota'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.quota_limits import QuotaLimits
        from ..models.scope_quota import ScopeQuota
        from ..models.tenant_image_quota import TenantImageQuota
        tenant = self.tenant.to_dict()

        member_defaults = self.member_defaults.to_dict()

        admin_member_defaults = self.admin_member_defaults.to_dict()

        images = self.images.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant": tenant,
            "member_defaults": member_defaults,
            "admin_member_defaults": admin_member_defaults,
            "images": images,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.quota_limits import QuotaLimits
        from ..models.scope_quota import ScopeQuota
        from ..models.tenant_image_quota import TenantImageQuota
        d = dict(src_dict)
        tenant = ScopeQuota.from_dict(d.pop("tenant"))




        member_defaults = QuotaLimits.from_dict(d.pop("member_defaults"))




        admin_member_defaults = QuotaLimits.from_dict(d.pop("admin_member_defaults"))




        images = TenantImageQuota.from_dict(d.pop("images"))




        tenant_quota = cls(
            tenant=tenant,
            member_defaults=member_defaults,
            admin_member_defaults=admin_member_defaults,
            images=images,
        )


        tenant_quota.additional_properties = d
        return tenant_quota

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
