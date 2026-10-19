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

from ..models.login_request_refresh_token_delivery import (
    LoginRequestRefreshTokenDelivery,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="LoginRequest")



@_attrs_define
class LoginRequest:
    """ 
        Attributes:
            email (str):
            password (str):
            device (Union[Unset, str]): 客户端自报的设备名，用于登录设备列表
            refresh_token_delivery (Union[Unset, LoginRequestRefreshTokenDelivery]): Refresh Token 的下发方式。Web 端用
                `cookie`；桌面端与命令行用 `body`。 Default: LoginRequestRefreshTokenDelivery.COOKIE.
     """

    email: str
    password: str
    device: Union[Unset, str] = UNSET
    refresh_token_delivery: Union[Unset, LoginRequestRefreshTokenDelivery] = LoginRequestRefreshTokenDelivery.COOKIE
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        email = self.email

        password = self.password

        device = self.device

        refresh_token_delivery: Union[Unset, str] = UNSET
        if not isinstance(self.refresh_token_delivery, Unset):
            refresh_token_delivery = self.refresh_token_delivery.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "email": email,
            "password": password,
        })
        if device is not UNSET:
            field_dict["device"] = device
        if refresh_token_delivery is not UNSET:
            field_dict["refresh_token_delivery"] = refresh_token_delivery

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        email = d.pop("email")

        password = d.pop("password")

        device = d.pop("device", UNSET)

        _refresh_token_delivery = d.pop("refresh_token_delivery", UNSET)
        refresh_token_delivery: Union[Unset, LoginRequestRefreshTokenDelivery]
        if isinstance(_refresh_token_delivery,  Unset):
            refresh_token_delivery = UNSET
        else:
            refresh_token_delivery = LoginRequestRefreshTokenDelivery(_refresh_token_delivery)




        login_request = cls(
            email=email,
            password=password,
            device=device,
            refresh_token_delivery=refresh_token_delivery,
        )


        login_request.additional_properties = d
        return login_request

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
