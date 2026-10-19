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
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.role_mapping import RoleMapping





T = TypeVar("T", bound="SSOConfigInput")



@_attrs_define
class SSOConfigInput:
    """ 
        Attributes:
            issuer (str):
            client_id (str):
            role_mappings (list['RoleMapping']):
            enabled (bool):
            client_secret (Union[Unset, str]):
            groups_claim (Union[Unset, str]):  Default: 'groups'.
            default_role (Union[Unset, SSOConfigInputDefaultRole]):
     """

    issuer: str
    client_id: str
    role_mappings: list['RoleMapping']
    enabled: bool
    client_secret: Union[Unset, str] = UNSET
    groups_claim: Union[Unset, str] = 'groups'
    default_role: Union[Unset, SSOConfigInputDefaultRole] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.role_mapping import RoleMapping
        issuer = self.issuer

        client_id = self.client_id

        role_mappings = []
        for role_mappings_item_data in self.role_mappings:
            role_mappings_item = role_mappings_item_data.to_dict()
            role_mappings.append(role_mappings_item)



        enabled = self.enabled

        client_secret = self.client_secret

        groups_claim = self.groups_claim

        default_role: Union[Unset, str] = UNSET
        if not isinstance(self.default_role, Unset):
            default_role = self.default_role.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "issuer": issuer,
            "client_id": client_id,
            "role_mappings": role_mappings,
            "enabled": enabled,
        })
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
        issuer = d.pop("issuer")

        client_id = d.pop("client_id")

        role_mappings = []
        _role_mappings = d.pop("role_mappings")
        for role_mappings_item_data in (_role_mappings):
            role_mappings_item = RoleMapping.from_dict(role_mappings_item_data)



            role_mappings.append(role_mappings_item)


        enabled = d.pop("enabled")

        client_secret = d.pop("client_secret", UNSET)

        groups_claim = d.pop("groups_claim", UNSET)

        _default_role = d.pop("default_role", UNSET)
        default_role: Union[Unset, SSOConfigInputDefaultRole]
        if isinstance(_default_role,  Unset):
            default_role = UNSET
        else:
            default_role = SSOConfigInputDefaultRole(_default_role)




        sso_config_input = cls(
            issuer=issuer,
            client_id=client_id,
            role_mappings=role_mappings,
            enabled=enabled,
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
