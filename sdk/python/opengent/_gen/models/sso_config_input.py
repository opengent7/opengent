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

from ..models.sso_config_input_default_role import SSOConfigInputDefaultRole
from ..models.sso_protocol import SSOProtocol
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.role_mapping import RoleMapping





T = TypeVar("T", bound="SSOConfigInput")



@_attrs_define
class SSOConfigInput:
    """ 
        Attributes:
            client_id (str): OIDC Client ID；飞书 App ID；钉钉 Client ID（AppKey）；企业微信企业 ID（corpid）
            role_mappings (list['RoleMapping']):
            enabled (bool):
            protocol (Union[Unset, SSOProtocol]): `oidc` 为标准 OIDC（授权码 + PKCE）；`feishu`、`dingtalk`、`wecom`
                为飞书、钉钉、企业微信的网页登录（M5 T5）。
                国内协议没有组声明，登录时使用 `default_role`（必填），`role_mappings` 不生效。
                 Default: SSOProtocol.OIDC.
            issuer (Union[Unset, str]): OIDC 必填；国内协议忽略
            org_id (Union[Unset, str]): 飞书 / 钉钉可选，只允许该组织（tenant_key / corpId）的用户登录
            agent_id (Union[Unset, str]): 企业微信必填，自建应用的 AgentId
            client_secret (Union[Unset, str]):
            groups_claim (Union[Unset, str]):  Default: 'groups'.
            default_role (Union[Unset, SSOConfigInputDefaultRole]):
     """

    client_id: str
    role_mappings: list['RoleMapping']
    enabled: bool
    protocol: Union[Unset, SSOProtocol] = SSOProtocol.OIDC
    issuer: Union[Unset, str] = UNSET
    org_id: Union[Unset, str] = UNSET
    agent_id: Union[Unset, str] = UNSET
    client_secret: Union[Unset, str] = UNSET
    groups_claim: Union[Unset, str] = 'groups'
    default_role: Union[Unset, SSOConfigInputDefaultRole] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.role_mapping import RoleMapping
        client_id = self.client_id

        role_mappings = []
        for role_mappings_item_data in self.role_mappings:
            role_mappings_item = role_mappings_item_data.to_dict()
            role_mappings.append(role_mappings_item)



        enabled = self.enabled

        protocol: Union[Unset, str] = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value


        issuer = self.issuer

        org_id = self.org_id

        agent_id = self.agent_id

        client_secret = self.client_secret

        groups_claim = self.groups_claim

        default_role: Union[Unset, str] = UNSET
        if not isinstance(self.default_role, Unset):
            default_role = self.default_role.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "client_id": client_id,
            "role_mappings": role_mappings,
            "enabled": enabled,
        })
        if protocol is not UNSET:
            field_dict["protocol"] = protocol
        if issuer is not UNSET:
            field_dict["issuer"] = issuer
        if org_id is not UNSET:
            field_dict["org_id"] = org_id
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if client_secret is not UNSET:
            field_dict["client_secret"] = client_secret
        if groups_claim is not UNSET:
            field_dict["groups_claim"] = groups_claim
        if default_role is not UNSET:
            field_dict["default_role"] = default_role

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.role_mapping import RoleMapping
        d = dict(src_dict)
        client_id = d.pop("client_id")

        role_mappings = []
        _role_mappings = d.pop("role_mappings")
        for role_mappings_item_data in (_role_mappings):
            role_mappings_item = RoleMapping.from_dict(role_mappings_item_data)



            role_mappings.append(role_mappings_item)


        enabled = d.pop("enabled")

        _protocol = d.pop("protocol", UNSET)
        protocol: Union[Unset, SSOProtocol]
        if isinstance(_protocol,  Unset):
            protocol = UNSET
        else:
            protocol = SSOProtocol(_protocol)




        issuer = d.pop("issuer", UNSET)

        org_id = d.pop("org_id", UNSET)

        agent_id = d.pop("agent_id", UNSET)

        client_secret = d.pop("client_secret", UNSET)

        groups_claim = d.pop("groups_claim", UNSET)

        _default_role = d.pop("default_role", UNSET)
        default_role: Union[Unset, SSOConfigInputDefaultRole]
        if isinstance(_default_role,  Unset):
            default_role = UNSET
        else:
            default_role = SSOConfigInputDefaultRole(_default_role)




        sso_config_input = cls(
            client_id=client_id,
            role_mappings=role_mappings,
            enabled=enabled,
            protocol=protocol,
            issuer=issuer,
            org_id=org_id,
            agent_id=agent_id,
            client_secret=client_secret,
            groups_claim=groups_claim,
            default_role=default_role,
        )


        sso_config_input.additional_properties = d
        return sso_config_input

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
