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

from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressRuleApproval")



@_attrs_define
class EgressRuleApproval:
    """ 均为可选：提供 domain 或 cidr 时替换申请的范围（只能收窄，不能扩大）；to_tenant 为真时创建租户级规则。字段上限与新增规则相同，超出时返回 `INVALID_ARGUMENT`（`details.field`
    为 `domain`、`cidr` 或 `ports`）

        Example:
            {'domain': 'registry.npmjs.org', 'ports': [443], 'expires_at': '2026-11-25T08:00:00Z', 'to_tenant': False}

        Attributes:
            domain (Union[Unset, str]):
            cidr (Union[Unset, str]):
            ports (Union[Unset, list[int]]):
            expires_at (Union[Unset, datetime.datetime]):
            to_tenant (Union[Unset, bool]):
     """

    domain: Union[Unset, str] = UNSET
    cidr: Union[Unset, str] = UNSET
    ports: Union[Unset, list[int]] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    to_tenant: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        domain = self.domain

        cidr = self.cidr

        ports: Union[Unset, list[int]] = UNSET
        if not isinstance(self.ports, Unset):
            ports = self.ports



        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        to_tenant = self.to_tenant


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if domain is not UNSET:
            field_dict["domain"] = domain
        if cidr is not UNSET:
            field_dict["cidr"] = cidr
        if ports is not UNSET:
            field_dict["ports"] = ports
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if to_tenant is not UNSET:
            field_dict["to_tenant"] = to_tenant

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        domain = d.pop("domain", UNSET)

        cidr = d.pop("cidr", UNSET)

        ports = cast(list[int], d.pop("ports", UNSET))


        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        to_tenant = d.pop("to_tenant", UNSET)

        egress_rule_approval = cls(
            domain=domain,
            cidr=cidr,
            ports=ports,
            expires_at=expires_at,
            to_tenant=to_tenant,
        )


        egress_rule_approval.additional_properties = d
        return egress_rule_approval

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
