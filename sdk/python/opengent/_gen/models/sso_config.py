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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.role_mapping import RoleMapping





T = TypeVar("T", bound="SSOConfig")



@_attrs_define
class SSOConfig:
    """ 
        Attributes:
            issuer (str):
            client_id (str):
            client_secret_last4 (str):
            groups_claim (str):
            role_mappings (list['RoleMapping']):
            default_role (str): 为空表示没有映射匹配时拒绝登录
            enabled (bool):
            callback_url (str): 需要在身份提供方登记的回调地址
            login_url (str): 本租户成员的 SSO 登录入口
     """

    issuer: str
    client_id: str
    client_secret_last4: str
    groups_claim: str
    role_mappings: list['RoleMapping']
    default_role: str
    enabled: bool
    callback_url: str
    login_url: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.role_mapping import RoleMapping
        issuer = self.issuer

        client_id = self.client_id

        client_secret_last4 = self.client_secret_last4

        groups_claim = self.groups_claim

        role_mappings = []
        for role_mappings_item_data in self.role_mappings:
            role_mappings_item = role_mappings_item_data.to_dict()
            role_mappings.append(role_mappings_item)



        default_role = self.default_role

        enabled = self.enabled

        callback_url = self.callback_url

        login_url = self.login_url


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "issuer": issuer,
            "client_id": client_id,
            "client_secret_last4": client_secret_last4,
            "groups_claim": groups_claim,
            "role_mappings": role_mappings,
            "default_role": default_role,
            "enabled": enabled,
            "callback_url": callback_url,
            "login_url": login_url,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.role_mapping import RoleMapping
        d = dict(src_dict)
        issuer = d.pop("issuer")

        client_id = d.pop("client_id")

        client_secret_last4 = d.pop("client_secret_last4")

        groups_claim = d.pop("groups_claim")

        role_mappings = []
        _role_mappings = d.pop("role_mappings")
        for role_mappings_item_data in (_role_mappings):
            role_mappings_item = RoleMapping.from_dict(role_mappings_item_data)



            role_mappings.append(role_mappings_item)


        default_role = d.pop("default_role")

        enabled = d.pop("enabled")

        callback_url = d.pop("callback_url")

        login_url = d.pop("login_url")

        sso_config = cls(
            issuer=issuer,
            client_id=client_id,
            client_secret_last4=client_secret_last4,
            groups_claim=groups_claim,
            role_mappings=role_mappings,
            default_role=default_role,
            enabled=enabled,
            callback_url=callback_url,
            login_url=login_url,
        )


        sso_config.additional_properties = d
        return sso_config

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
