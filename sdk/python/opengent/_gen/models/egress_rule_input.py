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

from ..models.egress_rule_input_action import EgressRuleInputAction
from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressRuleInput")



@_attrs_define
class EgressRuleInput:
    """ 
        Attributes:
            action (EgressRuleInputAction):
            project_id (Union[Unset, str]): 为空表示租户级规则
            domain (Union[Unset, str]): 域名，支持 `*.` 通配；与 cidr 二选一
            cidr (Union[Unset, str]): IP 或 CIDR；与 domain 二选一
            ports (Union[Unset, list[int]]): 缺省为 80、443
            expires_at (Union[Unset, datetime.datetime]): 临时规则的到期时间；缺省为永久
            description (Union[Unset, str]):
     """

    action: EgressRuleInputAction
    project_id: Union[Unset, str] = UNSET
    domain: Union[Unset, str] = UNSET
    cidr: Union[Unset, str] = UNSET
    ports: Union[Unset, list[int]] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    description: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        action = self.action.value

        project_id = self.project_id

        domain = self.domain

        cidr = self.cidr

        ports: Union[Unset, list[int]] = UNSET
        if not isinstance(self.ports, Unset):
            ports = self.ports



        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        description = self.description


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "action": action,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if domain is not UNSET:
            field_dict["domain"] = domain
        if cidr is not UNSET:
            field_dict["cidr"] = cidr
        if ports is not UNSET:
            field_dict["ports"] = ports
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if description is not UNSET:
            field_dict["description"] = description

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        action = EgressRuleInputAction(d.pop("action"))




        project_id = d.pop("project_id", UNSET)

        domain = d.pop("domain", UNSET)

        cidr = d.pop("cidr", UNSET)

        ports = cast(list[int], d.pop("ports", UNSET))


        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        description = d.pop("description", UNSET)

        egress_rule_input = cls(
            action=action,
            project_id=project_id,
            domain=domain,
            cidr=cidr,
            ports=ports,
            expires_at=expires_at,
            description=description,
        )


        egress_rule_input.additional_properties = d
        return egress_rule_input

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
