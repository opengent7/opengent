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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.tenant_membership import TenantMembership
  from ..models.user import User





T = TypeVar("T", bound="Me")



@_attrs_define
class Me:
    """ 
        Attributes:
            user (User):
            tenants (list['TenantMembership']):
            last_tenant_id (Union[Unset, str]):
     """

    user: 'User'
    tenants: list['TenantMembership']
    last_tenant_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.tenant_membership import TenantMembership
        from ..models.user import User
        user = self.user.to_dict()

        tenants = []
        for tenants_item_data in self.tenants:
            tenants_item = tenants_item_data.to_dict()
            tenants.append(tenants_item)



        last_tenant_id = self.last_tenant_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "user": user,
            "tenants": tenants,
        })
        if last_tenant_id is not UNSET:
            field_dict["last_tenant_id"] = last_tenant_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.tenant_membership import TenantMembership
        from ..models.user import User
        d = dict(src_dict)
        user = User.from_dict(d.pop("user"))




        tenants = []
        _tenants = d.pop("tenants")
        for tenants_item_data in (_tenants):
            tenants_item = TenantMembership.from_dict(tenants_item_data)



            tenants.append(tenants_item)


        last_tenant_id = d.pop("last_tenant_id", UNSET)

        me = cls(
            user=user,
            tenants=tenants,
            last_tenant_id=last_tenant_id,
        )


        me.additional_properties = d
        return me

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
