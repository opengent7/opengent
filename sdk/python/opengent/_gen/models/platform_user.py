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

from ..models.platform_user_status import PlatformUserStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.platform_user_tenant import PlatformUserTenant





T = TypeVar("T", bound="PlatformUser")



@_attrs_define
class PlatformUser:
    """ 
        Attributes:
            id (str):
            email (str):
            name (str):
            status (PlatformUserStatus):
            is_super_admin (bool):
            tenants (list['PlatformUserTenant']):
            created_at (datetime.datetime):
            last_login_at (Union[Unset, datetime.datetime]):
     """

    id: str
    email: str
    name: str
    status: PlatformUserStatus
    is_super_admin: bool
    tenants: list['PlatformUserTenant']
    created_at: datetime.datetime
    last_login_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.platform_user_tenant import PlatformUserTenant
        id = self.id

        email = self.email

        name = self.name

        status = self.status.value

        is_super_admin = self.is_super_admin

        tenants = []
        for tenants_item_data in self.tenants:
            tenants_item = tenants_item_data.to_dict()
            tenants.append(tenants_item)



        created_at = self.created_at.isoformat()

        last_login_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_login_at, Unset):
            last_login_at = self.last_login_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "email": email,
            "name": name,
            "status": status,
            "is_super_admin": is_super_admin,
            "tenants": tenants,
            "created_at": created_at,
        })
        if last_login_at is not UNSET:
            field_dict["last_login_at"] = last_login_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.platform_user_tenant import PlatformUserTenant
        d = dict(src_dict)
        id = d.pop("id")

        email = d.pop("email")

        name = d.pop("name")

        status = PlatformUserStatus(d.pop("status"))




        is_super_admin = d.pop("is_super_admin")

        tenants = []
        _tenants = d.pop("tenants")
        for tenants_item_data in (_tenants):
            tenants_item = PlatformUserTenant.from_dict(tenants_item_data)



            tenants.append(tenants_item)


        created_at = isoparse(d.pop("created_at"))




        _last_login_at = d.pop("last_login_at", UNSET)
        last_login_at: Union[Unset, datetime.datetime]
        if isinstance(_last_login_at,  Unset):
            last_login_at = UNSET
        else:
            last_login_at = isoparse(_last_login_at)




        platform_user = cls(
            id=id,
            email=email,
            name=name,
            status=status,
            is_super_admin=is_super_admin,
            tenants=tenants,
            created_at=created_at,
            last_login_at=last_login_at,
        )


        platform_user.additional_properties = d
        return platform_user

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
