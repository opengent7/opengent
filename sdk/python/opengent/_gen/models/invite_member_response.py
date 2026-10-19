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

from ..models.invite_member_response_status import InviteMemberResponseStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.invitation import Invitation





T = TypeVar("T", bound="InviteMemberResponse")



@_attrs_define
class InviteMemberResponse:
    """ 
        Attributes:
            status (InviteMemberResponseStatus):
            email_sent (bool): 通知邮件是否已发出；未配置 SMTP 或发送失败时为 false（邀请仍然有效，修复邮件配置后重新邀请）
            user_id (Union[Unset, str]): `joined` 时为已加入的用户
            invitation (Union[Unset, Invitation]):
     """

    status: InviteMemberResponseStatus
    email_sent: bool
    user_id: Union[Unset, str] = UNSET
    invitation: Union[Unset, 'Invitation'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.invitation import Invitation
        status = self.status.value

        email_sent = self.email_sent

        user_id = self.user_id

        invitation: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.invitation, Unset):
            invitation = self.invitation.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "status": status,
            "email_sent": email_sent,
        })
        if user_id is not UNSET:
            field_dict["user_id"] = user_id
        if invitation is not UNSET:
            field_dict["invitation"] = invitation

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.invitation import Invitation
        d = dict(src_dict)
        status = InviteMemberResponseStatus(d.pop("status"))




        email_sent = d.pop("email_sent")

        user_id = d.pop("user_id", UNSET)

        _invitation = d.pop("invitation", UNSET)
        invitation: Union[Unset, Invitation]
        if isinstance(_invitation,  Unset):
            invitation = UNSET
        else:
            invitation = Invitation.from_dict(_invitation)




        invite_member_response = cls(
            status=status,
            email_sent=email_sent,
            user_id=user_id,
            invitation=invitation,
        )


        invite_member_response.additional_properties = d
        return invite_member_response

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
