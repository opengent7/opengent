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

from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateTenantResponseAdmin")



@_attrs_define
class CreateTenantResponseAdmin:
    """ 
        Attributes:
            user_id (str):
            email (str):
            created (bool): 是否新建了账号
            initial_password (Union[Unset, str]): 仅在新建账号时返回一次，首次登录后必须修改
     """

    user_id: str
    email: str
    created: bool
    initial_password: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        user_id = self.user_id

        email = self.email

        created = self.created

        initial_password = self.initial_password


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "user_id": user_id,
            "email": email,
            "created": created,
        })
        if initial_password is not UNSET:
            field_dict["initial_password"] = initial_password

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        user_id = d.pop("user_id")

        email = d.pop("email")

        created = d.pop("created")

        initial_password = d.pop("initial_password", UNSET)

        create_tenant_response_admin = cls(
            user_id=user_id,
            email=email,
            created=created,
            initial_password=initial_password,
        )


        create_tenant_response_admin.additional_properties = d
        return create_tenant_response_admin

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
