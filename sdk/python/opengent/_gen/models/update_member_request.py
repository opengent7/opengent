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

from ..models.update_member_request_role import UpdateMemberRequestRole
from ..models.update_member_request_status import UpdateMemberRequestStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateMemberRequest")



@_attrs_define
class UpdateMemberRequest:
    """ 
        Attributes:
            role (Union[Unset, UpdateMemberRequestRole]):
            status (Union[Unset, UpdateMemberRequestStatus]):
     """

    role: Union[Unset, UpdateMemberRequestRole] = UNSET
    status: Union[Unset, UpdateMemberRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        role: Union[Unset, str] = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value


        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if role is not UNSET:
            field_dict["role"] = role
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _role = d.pop("role", UNSET)
        role: Union[Unset, UpdateMemberRequestRole]
        if isinstance(_role,  Unset):
            role = UNSET
        else:
            role = UpdateMemberRequestRole(_role)




        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateMemberRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateMemberRequestStatus(_status)




        update_member_request = cls(
            role=role,
            status=status,
        )


        update_member_request.additional_properties = d
        return update_member_request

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
