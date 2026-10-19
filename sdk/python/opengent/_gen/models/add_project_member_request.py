from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.add_project_member_request_role import AddProjectMemberRequestRole
from ..types import UNSET, Unset

T = TypeVar("T", bound="AddProjectMemberRequest")



@_attrs_define
class AddProjectMemberRequest:
    """ 
        Attributes:
            user_id (str):
            role (AddProjectMemberRequestRole):
     """

    user_id: str
    role: AddProjectMemberRequestRole
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        user_id = self.user_id

        role = self.role.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "user_id": user_id,
            "role": role,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        user_id = d.pop("user_id")

        role = AddProjectMemberRequestRole(d.pop("role"))




        add_project_member_request = cls(
            user_id=user_id,
            role=role,
        )


        add_project_member_request.additional_properties = d
        return add_project_member_request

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
