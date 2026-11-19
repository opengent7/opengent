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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tenant_membership_role import TenantMembershipRole
from ..models.tenant_membership_status import TenantMembershipStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantMembership")



@_attrs_define
class TenantMembership:
    """ 
        Attributes:
            id (str):
            slug (str):
            name (str):
            role (TenantMembershipRole):
            status (TenantMembershipStatus): 租户状态
            manages_projects (Union[Unset, bool]): 是否在该租户担任至少一个项目的项目管理员（`member` 角色据此判断能否使用 Admin Web）
     """

    id: str
    slug: str
    name: str
    role: TenantMembershipRole
    status: TenantMembershipStatus
    manages_projects: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        slug = self.slug

        name = self.name

        role = self.role.value

        status = self.status.value

        manages_projects = self.manages_projects


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "slug": slug,
            "name": name,
            "role": role,
            "status": status,
        })
        if manages_projects is not UNSET:
            field_dict["manages_projects"] = manages_projects

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        slug = d.pop("slug")

        name = d.pop("name")

        role = TenantMembershipRole(d.pop("role"))




        status = TenantMembershipStatus(d.pop("status"))




        manages_projects = d.pop("manages_projects", UNSET)

        tenant_membership = cls(
            id=id,
            slug=slug,
            name=name,
            role=role,
            status=status,
            manages_projects=manages_projects,
        )


        tenant_membership.additional_properties = d
        return tenant_membership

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
