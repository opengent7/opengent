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

from ..types import UNSET, Unset

T = TypeVar("T", bound="RegistryToken")



@_attrs_define
class RegistryToken:
    """ 
        Attributes:
            token (str): 仓库令牌（JWT）
            access_token (str): 与 token 相同（OAuth2 客户端读取此字段）
            expires_in (int): 有效秒数 Example: 300.
            issued_at (datetime.datetime):
     """

    token: str
    access_token: str
    expires_in: int
    issued_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        token = self.token

        access_token = self.access_token

        expires_in = self.expires_in

        issued_at = self.issued_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "token": token,
            "access_token": access_token,
            "expires_in": expires_in,
            "issued_at": issued_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        token = d.pop("token")

        access_token = d.pop("access_token")

        expires_in = d.pop("expires_in")

        issued_at = isoparse(d.pop("issued_at"))




        registry_token = cls(
            token=token,
            access_token=access_token,
            expires_in=expires_in,
            issued_at=issued_at,
        )


        registry_token.additional_properties = d
        return registry_token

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
