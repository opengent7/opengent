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

from ..models.native_authorization_request_code_challenge_method import (
    NativeAuthorizationRequestCodeChallengeMethod,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="NativeAuthorizationRequest")



@_attrs_define
class NativeAuthorizationRequest:
    """ 
        Attributes:
            code_challenge (str): PKCE S256 挑战值（base64url，无填充）
            code_challenge_method (NativeAuthorizationRequestCodeChallengeMethod):
            redirect_uri (str):
            state (Union[Unset, str]): 客户端生成的随机值，原样附加在 `redirect_url` 中
     """

    code_challenge: str
    code_challenge_method: NativeAuthorizationRequestCodeChallengeMethod
    redirect_uri: str
    state: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code_challenge = self.code_challenge

        code_challenge_method = self.code_challenge_method.value

        redirect_uri = self.redirect_uri

        state = self.state


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code_challenge": code_challenge,
            "code_challenge_method": code_challenge_method,
            "redirect_uri": redirect_uri,
        })
        if state is not UNSET:
            field_dict["state"] = state

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code_challenge = d.pop("code_challenge")

        code_challenge_method = NativeAuthorizationRequestCodeChallengeMethod(d.pop("code_challenge_method"))




        redirect_uri = d.pop("redirect_uri")

        state = d.pop("state", UNSET)

        native_authorization_request = cls(
            code_challenge=code_challenge,
            code_challenge_method=code_challenge_method,
            redirect_uri=redirect_uri,
            state=state,
        )


        native_authorization_request.additional_properties = d
        return native_authorization_request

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
