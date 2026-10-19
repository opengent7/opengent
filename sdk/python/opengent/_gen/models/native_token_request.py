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

from ..types import UNSET, Unset

T = TypeVar("T", bound="NativeTokenRequest")



@_attrs_define
class NativeTokenRequest:
    """ 
        Attributes:
            code (str):
            code_verifier (str):
            redirect_uri (str):
            device (Union[Unset, str]): 显示在登录设备列表中的名称
     """

    code: str
    code_verifier: str
    redirect_uri: str
    device: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code

        code_verifier = self.code_verifier

        redirect_uri = self.redirect_uri

        device = self.device


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "code_verifier": code_verifier,
            "redirect_uri": redirect_uri,
        })
        if device is not UNSET:
            field_dict["device"] = device

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = d.pop("code")

        code_verifier = d.pop("code_verifier")

        redirect_uri = d.pop("redirect_uri")

        device = d.pop("device", UNSET)

        native_token_request = cls(
            code=code,
            code_verifier=code_verifier,
            redirect_uri=redirect_uri,
            device=device,
        )


        native_token_request.additional_properties = d
        return native_token_request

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
