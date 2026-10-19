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
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.invitation_preview_role import InvitationPreviewRole
from ..types import UNSET, Unset

T = TypeVar("T", bound="InvitationPreview")



@_attrs_define
class InvitationPreview:
    """ 
        Attributes:
            tenant_name (str):
            tenant_slug (str):
            email (str):
            role (InvitationPreviewRole):
            expires_at (datetime.datetime):
     """

    tenant_name: str
    tenant_slug: str
    email: str
    role: InvitationPreviewRole
    expires_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        tenant_name = self.tenant_name

        tenant_slug = self.tenant_slug

        email = self.email

        role = self.role.value

        expires_at = self.expires_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant_name": tenant_name,
            "tenant_slug": tenant_slug,
            "email": email,
            "role": role,
            "expires_at": expires_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tenant_name = d.pop("tenant_name")

        tenant_slug = d.pop("tenant_slug")

        email = d.pop("email")

        role = InvitationPreviewRole(d.pop("role"))




        expires_at = isoparse(d.pop("expires_at"))




        invitation_preview = cls(
            tenant_name=tenant_name,
            tenant_slug=tenant_slug,
            email=email,
            role=role,
            expires_at=expires_at,
        )


        invitation_preview.additional_properties = d
        return invitation_preview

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
