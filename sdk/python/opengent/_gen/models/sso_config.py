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

from ..models.sso_protocol import SSOProtocol
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.role_mapping import RoleMapping





T = TypeVar("T", bound="SSOConfig")



@_attrs_define
class SSOConfig:
    """ 
        Attributes:
            protocol (SSOProtocol): `oidc` 为标准 OIDC（授权码 + PKCE）；`feishu`、`dingtalk`、`wecom` 为飞书、钉钉、企业微信的网页登录（M5 T5）。
                国内协议没有组声明，登录时使用 `default_role`（必填），`role_mappings` 不生效。
            issuer (str): OIDC 为 Issuer；国内协议为平台生成的身份签发方（`<protocol>:<client_id>`）
            client_id (str):
            client_secret_last4 (str):
            groups_claim (str):
            role_mappings (list['RoleMapping']):
            default_role (str): 为空表示没有映射匹配时拒绝登录
            enabled (bool):
            callback_url (str): 需要在身份提供方登记的回调地址
            login_url (str): 本租户成员的 SSO 登录入口
            org_id (Union[Unset, str]): 只允许该组织的用户登录（飞书 tenant_key、钉钉 corpId）；为空表示不限制
            agent_id (Union[Unset, str]): 企业微信自建应用的 AgentId
     """

    protocol: SSOProtocol
    issuer: str
    client_id: str
    client_secret_last4: str
    groups_claim: str
    role_mappings: list['RoleMapping']
    default_role: str
    enabled: bool
    callback_url: str
    login_url: str
    org_id: Union[Unset, str] = UNSET
    agent_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.role_mapping import RoleMapping
        protocol = self.protocol.value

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

        org_id = self.org_id

        agent_id = self.agent_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "protocol": protocol,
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
        if org_id is not UNSET:
            field_dict["org_id"] = org_id
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.role_mapping import RoleMapping
        d = dict(src_dict)
        protocol = SSOProtocol(d.pop("protocol"))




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

        org_id = d.pop("org_id", UNSET)

        agent_id = d.pop("agent_id", UNSET)

        sso_config = cls(
            protocol=protocol,
            issuer=issuer,
            client_id=client_id,
            client_secret_last4=client_secret_last4,
            groups_claim=groups_claim,
            role_mappings=role_mappings,
            default_role=default_role,
            enabled=enabled,
            callback_url=callback_url,
            login_url=login_url,
            org_id=org_id,
            agent_id=agent_id,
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
