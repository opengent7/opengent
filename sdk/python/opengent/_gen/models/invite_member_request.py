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

from ..models.invite_member_request_role import InviteMemberRequestRole
from ..types import UNSET, Unset

T = TypeVar("T", bound="InviteMemberRequest")



@_attrs_define
class InviteMemberRequest:
    """ 
        Attributes:
            email (str):
            role (InviteMemberRequestRole):
            project_ids (Union[Unset, list[str]]): 以项目成员身份加入的项目；超过 50 个返回 `INVALID_ARGUMENT`（`details.field=project_ids`）
     """

    email: str
    role: InviteMemberRequestRole
    project_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        email = self.email

        role = self.role.value

        project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.project_ids, Unset):
            project_ids = self.project_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "email": email,
            "role": role,
        })
        if project_ids is not UNSET:
            field_dict["project_ids"] = project_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        email = d.pop("email")

        role = InviteMemberRequestRole(d.pop("role"))




        project_ids = cast(list[str], d.pop("project_ids", UNSET))


        invite_member_request = cls(
            email=email,
            role=role,
            project_ids=project_ids,
        )


        invite_member_request.additional_properties = d
        return invite_member_request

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
