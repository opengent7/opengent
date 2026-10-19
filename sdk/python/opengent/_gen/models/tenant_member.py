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

from ..models.tenant_member_role import TenantMemberRole
from ..models.tenant_member_status import TenantMemberStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantMember")



@_attrs_define
class TenantMember:
    """ 
        Attributes:
            user_id (str):
            email (str):
            name (str):
            role (TenantMemberRole):
            status (TenantMemberStatus):
            joined_at (datetime.datetime):
            last_login_at (Union[Unset, datetime.datetime]): 最近成功登录时间；从未登录时省略
     """

    user_id: str
    email: str
    name: str
    role: TenantMemberRole
    status: TenantMemberStatus
    joined_at: datetime.datetime
    last_login_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        user_id = self.user_id

        email = self.email

        name = self.name

        role = self.role.value

        status = self.status.value

        joined_at = self.joined_at.isoformat()

        last_login_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_login_at, Unset):
            last_login_at = self.last_login_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "user_id": user_id,
            "email": email,
            "name": name,
            "role": role,
            "status": status,
            "joined_at": joined_at,
        })
        if last_login_at is not UNSET:
            field_dict["last_login_at"] = last_login_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        user_id = d.pop("user_id")

        email = d.pop("email")

        name = d.pop("name")

        role = TenantMemberRole(d.pop("role"))




        status = TenantMemberStatus(d.pop("status"))




        joined_at = isoparse(d.pop("joined_at"))




        _last_login_at = d.pop("last_login_at", UNSET)
        last_login_at: Union[Unset, datetime.datetime]
        if isinstance(_last_login_at,  Unset):
            last_login_at = UNSET
        else:
            last_login_at = isoparse(_last_login_at)




        tenant_member = cls(
            user_id=user_id,
            email=email,
            name=name,
            role=role,
            status=status,
            joined_at=joined_at,
            last_login_at=last_login_at,
        )


        tenant_member.additional_properties = d
        return tenant_member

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
