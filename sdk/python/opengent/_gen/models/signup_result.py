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

from ..models.signup_result_status import SignupResultStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="SignupResult")



@_attrs_define
class SignupResult:
    """ 
        Example:
            {'status': 'pending_approval', 'tenant_slug': 'example-labs'}

        Attributes:
            status (SignupResultStatus):
            tenant_slug (str):
            access_token (Union[Unset, str]): `approved` 时为登录得到的 Access Token
            refresh_token (Union[Unset, str]): 只在 `refresh_token_delivery` 为 `body` 时返回
            expires_in (Union[Unset, int]):
     """

    status: SignupResultStatus
    tenant_slug: str
    access_token: Union[Unset, str] = UNSET
    refresh_token: Union[Unset, str] = UNSET
    expires_in: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        status = self.status.value

        tenant_slug = self.tenant_slug

        access_token = self.access_token

        refresh_token = self.refresh_token

        expires_in = self.expires_in


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "status": status,
            "tenant_slug": tenant_slug,
        })
        if access_token is not UNSET:
            field_dict["access_token"] = access_token
        if refresh_token is not UNSET:
            field_dict["refresh_token"] = refresh_token
        if expires_in is not UNSET:
            field_dict["expires_in"] = expires_in

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        status = SignupResultStatus(d.pop("status"))




        tenant_slug = d.pop("tenant_slug")

        access_token = d.pop("access_token", UNSET)

        refresh_token = d.pop("refresh_token", UNSET)

        expires_in = d.pop("expires_in", UNSET)

        signup_result = cls(
            status=status,
            tenant_slug=tenant_slug,
            access_token=access_token,
            refresh_token=refresh_token,
            expires_in=expires_in,
        )


        signup_result.additional_properties = d
        return signup_result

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
