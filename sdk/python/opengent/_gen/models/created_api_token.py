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
    Union,
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.api_token_scopes_item import ApiTokenScopesItem
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreatedApiToken")



@_attrs_define
class CreatedApiToken:
    """ 
        Example:
            {'id': 'apt_01j9z3k6x8q2w5e7r9t1y3u5i7', 'name': 'laptop-cli', 'prefix': 'ogt_k3mP', 'last4': 'x7Qe', 'scopes':
                ['read', 'write'], 'expires_at': '2027-01-23T08:00:00Z', 'created_at': '2026-10-25T08:00:00Z', 'token':
                'ogt_k3mPq8Zr2Lw9Vb4Nc6Hd1Tf5Jx7Qe'}

        Attributes:
            id (str):
            name (str):
            prefix (str): 令牌开头（便于识别，例如 `ogt_k3mP`）
            last4 (str):
            scopes (list[ApiTokenScopesItem]):
            expires_at (datetime.datetime):
            created_at (datetime.datetime):
            token (str): 令牌（只在创建时返回一次）
            last_used_at (Union[Unset, datetime.datetime]):
     """

    id: str
    name: str
    prefix: str
    last4: str
    scopes: list[ApiTokenScopesItem]
    expires_at: datetime.datetime
    created_at: datetime.datetime
    token: str
    last_used_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        prefix = self.prefix

        last4 = self.last4

        scopes = []
        for scopes_item_data in self.scopes:
            scopes_item = scopes_item_data.value
            scopes.append(scopes_item)



        expires_at = self.expires_at.isoformat()

        created_at = self.created_at.isoformat()

        token = self.token

        last_used_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "prefix": prefix,
            "last4": last4,
            "scopes": scopes,
            "expires_at": expires_at,
            "created_at": created_at,
            "token": token,
        })
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        prefix = d.pop("prefix")

        last4 = d.pop("last4")

        scopes = []
        _scopes = d.pop("scopes")
        for scopes_item_data in (_scopes):
            scopes_item = ApiTokenScopesItem(scopes_item_data)



            scopes.append(scopes_item)


        expires_at = isoparse(d.pop("expires_at"))




        created_at = isoparse(d.pop("created_at"))




        token = d.pop("token")

        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: Union[Unset, datetime.datetime]
        if isinstance(_last_used_at,  Unset):
            last_used_at = UNSET
        else:
            last_used_at = isoparse(_last_used_at)




        created_api_token = cls(
            id=id,
            name=name,
            prefix=prefix,
            last4=last4,
            scopes=scopes,
            expires_at=expires_at,
            created_at=created_at,
            token=token,
            last_used_at=last_used_at,
        )


        created_api_token.additional_properties = d
        return created_api_token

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
