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

from ..models.egress_rule_request_status import EgressRuleRequestStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressRuleRequest")



@_attrs_define
class EgressRuleRequest:
    """ 
        Attributes:
            id (str):
            project_id (str):
            requested_by (str):
            domain (str):
            cidr (str):
            ports (list[int]):
            reason (str):
            status (EgressRuleRequestStatus):
            private (bool): 申请的是私有地址段（审批时高亮风险）
            decision_reason (str):
            created_at (datetime.datetime):
            expires_at (Union[Unset, datetime.datetime]):
            decided_by (Union[Unset, str]):
            decided_at (Union[Unset, datetime.datetime]):
            rule_id (Union[Unset, str]): 批准后创建的规则
     """

    id: str
    project_id: str
    requested_by: str
    domain: str
    cidr: str
    ports: list[int]
    reason: str
    status: EgressRuleRequestStatus
    private: bool
    decision_reason: str
    created_at: datetime.datetime
    expires_at: Union[Unset, datetime.datetime] = UNSET
    decided_by: Union[Unset, str] = UNSET
    decided_at: Union[Unset, datetime.datetime] = UNSET
    rule_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        project_id = self.project_id

        requested_by = self.requested_by

        domain = self.domain

        cidr = self.cidr

        ports = self.ports



        reason = self.reason

        status = self.status.value

        private = self.private

        decision_reason = self.decision_reason

        created_at = self.created_at.isoformat()

        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        decided_by = self.decided_by

        decided_at: Union[Unset, str] = UNSET
        if not isinstance(self.decided_at, Unset):
            decided_at = self.decided_at.isoformat()

        rule_id = self.rule_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "project_id": project_id,
            "requested_by": requested_by,
            "domain": domain,
            "cidr": cidr,
            "ports": ports,
            "reason": reason,
            "status": status,
            "private": private,
            "decision_reason": decision_reason,
            "created_at": created_at,
        })
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if decided_by is not UNSET:
            field_dict["decided_by"] = decided_by
        if decided_at is not UNSET:
            field_dict["decided_at"] = decided_at
        if rule_id is not UNSET:
            field_dict["rule_id"] = rule_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        project_id = d.pop("project_id")

        requested_by = d.pop("requested_by")

        domain = d.pop("domain")

        cidr = d.pop("cidr")

        ports = cast(list[int], d.pop("ports"))


        reason = d.pop("reason")

        status = EgressRuleRequestStatus(d.pop("status"))




        private = d.pop("private")

        decision_reason = d.pop("decision_reason")

        created_at = isoparse(d.pop("created_at"))




        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        decided_by = d.pop("decided_by", UNSET)

        _decided_at = d.pop("decided_at", UNSET)
        decided_at: Union[Unset, datetime.datetime]
        if isinstance(_decided_at,  Unset):
            decided_at = UNSET
        else:
            decided_at = isoparse(_decided_at)




        rule_id = d.pop("rule_id", UNSET)

        egress_rule_request = cls(
            id=id,
            project_id=project_id,
            requested_by=requested_by,
            domain=domain,
            cidr=cidr,
            ports=ports,
            reason=reason,
            status=status,
            private=private,
            decision_reason=decision_reason,
            created_at=created_at,
            expires_at=expires_at,
            decided_by=decided_by,
            decided_at=decided_at,
            rule_id=rule_id,
        )


        egress_rule_request.additional_properties = d
        return egress_rule_request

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
