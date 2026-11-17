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

from ..models.tenant_default_locale import TenantDefaultLocale
from ..models.tenant_status import TenantStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.branding import Branding
  from ..models.maintenance_window import MaintenanceWindow
  from ..models.quotas import Quotas
  from ..models.tenant_security_policy import TenantSecurityPolicy





T = TypeVar("T", bound="Tenant")



@_attrs_define
class Tenant:
    """ 
        Example:
            {'id': 'tnt_01j9z3k6x8q2w5e7r9t1y3u5i7', 'branding': {}, 'quota_overrides': {}, 'quotas': {}, 'security_policy':
                {'allow_member_capabilities': False, 'min_sandbox_level': 'standard'}, 'slug': 'acme', 'name': 'Acme', 'status':
                'active', 'plan_id': 'pln_default', 'default_locale': 'zh-CN', 'default_timezone': 'Asia/Shanghai',
                'created_at': '2026-10-10T08:00:00Z'}

        Attributes:
            id (str):
            slug (str):
            name (str):
            status (TenantStatus):
            plan_id (str):
            default_locale (TenantDefaultLocale):
            default_timezone (str): IANA 时区名
            quota_overrides (Quotas): 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。
            quotas (Quotas): 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。
            branding (Branding):
            security_policy (TenantSecurityPolicy):
            created_at (datetime.datetime):
            delete_after (Union[Unset, datetime.datetime]): 处于 `deleting` 时，删除宽限期到期的时间（之后清除全部租户数据）
            default_custom_image_id (Union[Unset, str]): 租户默认镜像（自定义镜像，plan-custom-images.md 3.2）；未设置时省略，实例在没有项目默认镜像时使用平台标准镜像
            maintenance_window (Union['MaintenanceWindow', None, Unset]): null 表示未配置维护窗口
     """

    id: str
    slug: str
    name: str
    status: TenantStatus
    plan_id: str
    default_locale: TenantDefaultLocale
    default_timezone: str
    quota_overrides: 'Quotas'
    quotas: 'Quotas'
    branding: 'Branding'
    security_policy: 'TenantSecurityPolicy'
    created_at: datetime.datetime
    delete_after: Union[Unset, datetime.datetime] = UNSET
    default_custom_image_id: Union[Unset, str] = UNSET
    maintenance_window: Union['MaintenanceWindow', None, Unset] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.branding import Branding
        from ..models.maintenance_window import MaintenanceWindow
        from ..models.quotas import Quotas
        from ..models.tenant_security_policy import TenantSecurityPolicy
        id = self.id

        slug = self.slug

        name = self.name

        status = self.status.value

        plan_id = self.plan_id

        default_locale = self.default_locale.value

        default_timezone = self.default_timezone

        quota_overrides = self.quota_overrides.to_dict()

        quotas = self.quotas.to_dict()

        branding = self.branding.to_dict()

        security_policy = self.security_policy.to_dict()

        created_at = self.created_at.isoformat()

        delete_after: Union[Unset, str] = UNSET
        if not isinstance(self.delete_after, Unset):
            delete_after = self.delete_after.isoformat()

        default_custom_image_id = self.default_custom_image_id

        maintenance_window: Union[None, Unset, dict[str, Any]]
        if isinstance(self.maintenance_window, Unset):
            maintenance_window = UNSET
        elif isinstance(self.maintenance_window, MaintenanceWindow):
            maintenance_window = self.maintenance_window.to_dict()
        else:
            maintenance_window = self.maintenance_window


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "slug": slug,
            "name": name,
            "status": status,
            "plan_id": plan_id,
            "default_locale": default_locale,
            "default_timezone": default_timezone,
            "quota_overrides": quota_overrides,
            "quotas": quotas,
            "branding": branding,
            "security_policy": security_policy,
            "created_at": created_at,
        })
        if delete_after is not UNSET:
            field_dict["delete_after"] = delete_after
        if default_custom_image_id is not UNSET:
            field_dict["default_custom_image_id"] = default_custom_image_id
        if maintenance_window is not UNSET:
            field_dict["maintenance_window"] = maintenance_window

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.branding import Branding
        from ..models.maintenance_window import MaintenanceWindow
        from ..models.quotas import Quotas
        from ..models.tenant_security_policy import TenantSecurityPolicy
        d = dict(src_dict)
        id = d.pop("id")

        slug = d.pop("slug")

        name = d.pop("name")

        status = TenantStatus(d.pop("status"))




        plan_id = d.pop("plan_id")

        default_locale = TenantDefaultLocale(d.pop("default_locale"))




        default_timezone = d.pop("default_timezone")

        quota_overrides = Quotas.from_dict(d.pop("quota_overrides"))




        quotas = Quotas.from_dict(d.pop("quotas"))




        branding = Branding.from_dict(d.pop("branding"))




        security_policy = TenantSecurityPolicy.from_dict(d.pop("security_policy"))




        created_at = isoparse(d.pop("created_at"))




        _delete_after = d.pop("delete_after", UNSET)
        delete_after: Union[Unset, datetime.datetime]
        if isinstance(_delete_after,  Unset):
            delete_after = UNSET
        else:
            delete_after = isoparse(_delete_after)




        default_custom_image_id = d.pop("default_custom_image_id", UNSET)

        def _parse_maintenance_window(data: object) -> Union['MaintenanceWindow', None, Unset]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, dict):
                    raise TypeError()
                maintenance_window_type_1 = MaintenanceWindow.from_dict(data)



                return maintenance_window_type_1
            except: # noqa: E722
                pass
            return cast(Union['MaintenanceWindow', None, Unset], data)

        maintenance_window = _parse_maintenance_window(d.pop("maintenance_window", UNSET))


        tenant = cls(
            id=id,
            slug=slug,
            name=name,
            status=status,
            plan_id=plan_id,
            default_locale=default_locale,
            default_timezone=default_timezone,
            quota_overrides=quota_overrides,
            quotas=quotas,
            branding=branding,
            security_policy=security_policy,
            created_at=created_at,
            delete_after=delete_after,
            default_custom_image_id=default_custom_image_id,
            maintenance_window=maintenance_window,
        )


        tenant.additional_properties = d
        return tenant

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
