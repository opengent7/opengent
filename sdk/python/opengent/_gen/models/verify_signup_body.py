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

from ..models.verify_signup_body_refresh_token_delivery import (
    VerifySignupBodyRefreshTokenDelivery,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="VerifySignupBody")



@_attrs_define
class VerifySignupBody:
    """ 
        Attributes:
            token (str):
            refresh_token_delivery (Union[Unset, VerifySignupBodyRefreshTokenDelivery]): `approved` 时 Refresh Token
                的下发方式，与登录相同：Web 端用 `cookie`，其他客户端用 `body`。 Default: VerifySignupBodyRefreshTokenDelivery.COOKIE.
     """

    token: str
    refresh_token_delivery: Union[Unset, VerifySignupBodyRefreshTokenDelivery] = VerifySignupBodyRefreshTokenDelivery.COOKIE
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        token = self.token

        refresh_token_delivery: Union[Unset, str] = UNSET
        if not isinstance(self.refresh_token_delivery, Unset):
            refresh_token_delivery = self.refresh_token_delivery.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "token": token,
        })
        if refresh_token_delivery is not UNSET:
            field_dict["refresh_token_delivery"] = refresh_token_delivery

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        token = d.pop("token")

        _refresh_token_delivery = d.pop("refresh_token_delivery", UNSET)
        refresh_token_delivery: Union[Unset, VerifySignupBodyRefreshTokenDelivery]
        if isinstance(_refresh_token_delivery,  Unset):
            refresh_token_delivery = UNSET
        else:
            refresh_token_delivery = VerifySignupBodyRefreshTokenDelivery(_refresh_token_delivery)




        verify_signup_body = cls(
            token=token,
            refresh_token_delivery=refresh_token_delivery,
        )


        verify_signup_body.additional_properties = d
        return verify_signup_body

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
