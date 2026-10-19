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

T = TypeVar("T", bound="EgressRuleRequestInput")



@_attrs_define
class EgressRuleRequestInput:
    """ 
        Attributes:
            project_id (str):
            reason (str):
            domain (Union[Unset, str]):
            cidr (Union[Unset, str]):
            ports (Union[Unset, list[int]]):
            expires_at (Union[Unset, datetime.datetime]): 临时放行的到期时间；缺省为永久
     """

    project_id: str
    reason: str
    domain: Union[Unset, str] = UNSET
    cidr: Union[Unset, str] = UNSET
    ports: Union[Unset, list[int]] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        project_id = self.project_id

        reason = self.reason

        domain = self.domain

        cidr = self.cidr

        ports: Union[Unset, list[int]] = UNSET
        if not isinstance(self.ports, Unset):
            ports = self.ports



        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "project_id": project_id,
            "reason": reason,
        })
        if domain is not UNSET:
            field_dict["domain"] = domain
        if cidr is not UNSET:
            field_dict["cidr"] = cidr
        if ports is not UNSET:
            field_dict["ports"] = ports
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        project_id = d.pop("project_id")

        reason = d.pop("reason")

        domain = d.pop("domain", UNSET)

        cidr = d.pop("cidr", UNSET)

        ports = cast(list[int], d.pop("ports", UNSET))


        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        egress_rule_request_input = cls(
            project_id=project_id,
            reason=reason,
            domain=domain,
            cidr=cidr,
            ports=ports,
            expires_at=expires_at,
        )


        egress_rule_request_input.additional_properties = d
        return egress_rule_request_input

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
