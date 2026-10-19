from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AcceptInvitationResponse")



@_attrs_define
class AcceptInvitationResponse:
    """ 
        Attributes:
            user_id (str):
            tenant_id (str):
            tenant_slug (str):
            account_created (bool):
     """

    user_id: str
    tenant_id: str
    tenant_slug: str
    account_created: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        user_id = self.user_id

        tenant_id = self.tenant_id

        tenant_slug = self.tenant_slug

        account_created = self.account_created


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "user_id": user_id,
            "tenant_id": tenant_id,
            "tenant_slug": tenant_slug,
            "account_created": account_created,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        user_id = d.pop("user_id")

        tenant_id = d.pop("tenant_id")

        tenant_slug = d.pop("tenant_slug")

        account_created = d.pop("account_created")

        accept_invitation_response = cls(
            user_id=user_id,
            tenant_id=tenant_id,
            tenant_slug=tenant_slug,
            account_created=account_created,
        )


        accept_invitation_response.additional_properties = d
        return accept_invitation_response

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
