from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.platform_user_tenant_role import PlatformUserTenantRole
from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformUserTenant")



@_attrs_define
class PlatformUserTenant:
    """ 
        Attributes:
            id (str):
            slug (str):
            role (PlatformUserTenantRole):
     """

    id: str
    slug: str
    role: PlatformUserTenantRole
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        slug = self.slug

        role = self.role.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "slug": slug,
            "role": role,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        slug = d.pop("slug")

        role = PlatformUserTenantRole(d.pop("role"))




        platform_user_tenant = cls(
            id=id,
            slug=slug,
            role=role,
        )


        platform_user_tenant.additional_properties = d
        return platform_user_tenant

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
