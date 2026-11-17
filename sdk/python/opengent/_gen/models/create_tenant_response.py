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
  from ..models.create_tenant_response_admin import CreateTenantResponseAdmin
  from ..models.tenant import Tenant





T = TypeVar("T", bound="CreateTenantResponse")



@_attrs_define
class CreateTenantResponse:
    """ 
        Attributes:
            tenant (Tenant):  Example: {'id': 'tnt_01j9z3k6x8q2w5e7r9t1y3u5i7', 'branding': {}, 'quota_overrides': {},
                'quotas': {}, 'security_policy': {'allow_member_capabilities': False, 'min_sandbox_level': 'standard'}, 'slug':
                'acme', 'name': 'Acme', 'status': 'active', 'plan_id': 'pln_default', 'default_locale': 'zh-CN',
                'default_timezone': 'Asia/Shanghai', 'created_at': '2026-10-10T08:00:00Z'}.
            admin (CreateTenantResponseAdmin):
            default_project_id (str):
     """

    tenant: 'Tenant'
    admin: 'CreateTenantResponseAdmin'
    default_project_id: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.create_tenant_response_admin import CreateTenantResponseAdmin
        from ..models.tenant import Tenant
        tenant = self.tenant.to_dict()

        admin = self.admin.to_dict()

        default_project_id = self.default_project_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant": tenant,
            "admin": admin,
            "default_project_id": default_project_id,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.create_tenant_response_admin import CreateTenantResponseAdmin
        from ..models.tenant import Tenant
        d = dict(src_dict)
        tenant = Tenant.from_dict(d.pop("tenant"))




        admin = CreateTenantResponseAdmin.from_dict(d.pop("admin"))




        default_project_id = d.pop("default_project_id")

        create_tenant_response = cls(
            tenant=tenant,
            admin=admin,
            default_project_id=default_project_id,
        )


        create_tenant_response.additional_properties = d
        return create_tenant_response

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
