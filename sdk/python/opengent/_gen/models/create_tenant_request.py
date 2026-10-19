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

from ..models.create_tenant_request_default_locale import (
  CreateTenantRequestDefaultLocale,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.create_tenant_request_admin import CreateTenantRequestAdmin





T = TypeVar("T", bound="CreateTenantRequest")



@_attrs_define
class CreateTenantRequest:
    """ 
        Attributes:
            name (str):
            slug (str): 小写字母、数字与连字符，用于 URL；部分保留字不可用
            admin (CreateTenantRequestAdmin):
            plan_id (Union[Unset, str]): 缺省使用默认套餐
            default_locale (Union[Unset, CreateTenantRequestDefaultLocale]):  Default:
                CreateTenantRequestDefaultLocale.ZH_CN.
            default_timezone (Union[Unset, str]):  Default: 'Asia/Shanghai'.
     """

    name: str
    slug: str
    admin: 'CreateTenantRequestAdmin'
    plan_id: Union[Unset, str] = UNSET
    default_locale: Union[Unset, CreateTenantRequestDefaultLocale] = CreateTenantRequestDefaultLocale.ZH_CN
    default_timezone: Union[Unset, str] = 'Asia/Shanghai'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.create_tenant_request_admin import CreateTenantRequestAdmin
        name = self.name

        slug = self.slug

        admin = self.admin.to_dict()

        plan_id = self.plan_id

        default_locale: Union[Unset, str] = UNSET
        if not isinstance(self.default_locale, Unset):
            default_locale = self.default_locale.value


        default_timezone = self.default_timezone


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "slug": slug,
            "admin": admin,
        })
        if plan_id is not UNSET:
            field_dict["plan_id"] = plan_id
        if default_locale is not UNSET:
            field_dict["default_locale"] = default_locale
        if default_timezone is not UNSET:
            field_dict["default_timezone"] = default_timezone

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.create_tenant_request_admin import CreateTenantRequestAdmin
        d = dict(src_dict)
        name = d.pop("name")

        slug = d.pop("slug")

        admin = CreateTenantRequestAdmin.from_dict(d.pop("admin"))




        plan_id = d.pop("plan_id", UNSET)

        _default_locale = d.pop("default_locale", UNSET)
        default_locale: Union[Unset, CreateTenantRequestDefaultLocale]
        if isinstance(_default_locale,  Unset):
            default_locale = UNSET
        else:
            default_locale = CreateTenantRequestDefaultLocale(_default_locale)




        default_timezone = d.pop("default_timezone", UNSET)

        create_tenant_request = cls(
            name=name,
            slug=slug,
            admin=admin,
            plan_id=plan_id,
            default_locale=default_locale,
            default_timezone=default_timezone,
        )


        create_tenant_request.additional_properties = d
        return create_tenant_request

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
