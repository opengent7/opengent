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

from ..models.egress_rule_action import EgressRuleAction
from ..models.egress_rule_source import EgressRuleSource
from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressRule")



@_attrs_define
class EgressRule:
    """ 
        Attributes:
            id (str):
            domain (str):
            cidr (str):
            ports (list[int]):
            action (EgressRuleAction):
            description (str): `manual` 规则为新增时填写的说明（最多 500 个字符）；`request` 规则为申请理由（最多 1000 个字符）
            source (EgressRuleSource): manual 为直接添加；request 为审批通过的申请；capability 为确认 MCP Server 或 Agent 插件需要的域名时添加
            private (bool): 放行了私有地址段（风险提示）
            created_by (str):
            created_at (datetime.datetime):
            project_id (Union[Unset, str]): 租户级规则缺省
            expires_at (Union[Unset, datetime.datetime]):
     """

    id: str
    domain: str
    cidr: str
    ports: list[int]
    action: EgressRuleAction
    description: str
    source: EgressRuleSource
    private: bool
    created_by: str
    created_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        domain = self.domain

        cidr = self.cidr

        ports = self.ports



        action = self.action.value

        description = self.description

        source = self.source.value

        private = self.private

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        project_id = self.project_id

        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "domain": domain,
            "cidr": cidr,
            "ports": ports,
            "action": action,
            "description": description,
            "source": source,
            "private": private,
            "created_by": created_by,
            "created_at": created_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        domain = d.pop("domain")

        cidr = d.pop("cidr")

        ports = cast(list[int], d.pop("ports"))


        action = EgressRuleAction(d.pop("action"))




        description = d.pop("description")

        source = EgressRuleSource(d.pop("source"))




        private = d.pop("private")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        project_id = d.pop("project_id", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        egress_rule = cls(
            id=id,
            domain=domain,
            cidr=cidr,
            ports=ports,
            action=action,
            description=description,
            source=source,
            private=private,
            created_by=created_by,
            created_at=created_at,
            project_id=project_id,
            expires_at=expires_at,
        )


        egress_rule.additional_properties = d
        return egress_rule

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
