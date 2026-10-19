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

from ..models.token_response_token_type import TokenResponseTokenType
from ..types import UNSET, Unset

T = TypeVar("T", bound="OIDCVerificationResponse")



@_attrs_define
class OIDCVerificationResponse:
    """ 
        Attributes:
            access_token (str):
            token_type (TokenResponseTokenType):
            expires_in (int): Access Token 剩余有效秒数
            must_change_password (bool): 为 true 时，除修改密码、查询当前用户与登出外的接口都返回 `PASSWORD_CHANGE_REQUIRED`
            return_to (str): 发起登录时保存并校验的站内路径，不含外部站点地址
            refresh_token (Union[Unset, str]): 仅 `body` 方式返回
     """

    access_token: str
    token_type: TokenResponseTokenType
    expires_in: int
    must_change_password: bool
    return_to: str
    refresh_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        access_token = self.access_token

        token_type = self.token_type.value

        expires_in = self.expires_in

        must_change_password = self.must_change_password

        return_to = self.return_to

        refresh_token = self.refresh_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "access_token": access_token,
            "token_type": token_type,
            "expires_in": expires_in,
            "must_change_password": must_change_password,
            "return_to": return_to,
        })
        if refresh_token is not UNSET:
            field_dict["refresh_token"] = refresh_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        access_token = d.pop("access_token")

        token_type = TokenResponseTokenType(d.pop("token_type"))




        expires_in = d.pop("expires_in")

        must_change_password = d.pop("must_change_password")

        return_to = d.pop("return_to")

        refresh_token = d.pop("refresh_token", UNSET)

        oidc_verification_response = cls(
            access_token=access_token,
            token_type=token_type,
            expires_in=expires_in,
            must_change_password=must_change_password,
            return_to=return_to,
            refresh_token=refresh_token,
        )


        oidc_verification_response.additional_properties = d
        return oidc_verification_response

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
