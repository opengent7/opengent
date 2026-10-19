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

from ..models.audit_log_actor_type import AuditLogActorType
from ..models.audit_log_result import AuditLogResult
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.audit_log_params import AuditLogParams





T = TypeVar("T", bound="AuditLog")



@_attrs_define
class AuditLog:
    """ 
        Attributes:
            id (str):
            actor_type (AuditLogActorType):
            actor_id (str):
            actor_role (str):
            ip (str):
            user_agent (str):
            action (str): 动作，取接口的 operationId
            resource_type (str):
            resource_id (str):
            params (AuditLogParams): 参数摘要，不含密钥、令牌等明文
            result (AuditLogResult):
            created_at (datetime.datetime):
            tenant_id (Union[Unset, str]): 不属于任何租户的记录（如登录失败）为空
     """

    id: str
    actor_type: AuditLogActorType
    actor_id: str
    actor_role: str
    ip: str
    user_agent: str
    action: str
    resource_type: str
    resource_id: str
    params: 'AuditLogParams'
    result: AuditLogResult
    created_at: datetime.datetime
    tenant_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.audit_log_params import AuditLogParams
        id = self.id

        actor_type = self.actor_type.value

        actor_id = self.actor_id

        actor_role = self.actor_role

        ip = self.ip

        user_agent = self.user_agent

        action = self.action

        resource_type = self.resource_type

        resource_id = self.resource_id

        params = self.params.to_dict()

        result = self.result.value

        created_at = self.created_at.isoformat()

        tenant_id = self.tenant_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "actor_type": actor_type,
            "actor_id": actor_id,
            "actor_role": actor_role,
            "ip": ip,
            "user_agent": user_agent,
            "action": action,
            "resource_type": resource_type,
            "resource_id": resource_id,
            "params": params,
            "result": result,
            "created_at": created_at,
        })
        if tenant_id is not UNSET:
            field_dict["tenant_id"] = tenant_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.audit_log_params import AuditLogParams
        d = dict(src_dict)
        id = d.pop("id")

        actor_type = AuditLogActorType(d.pop("actor_type"))




        actor_id = d.pop("actor_id")

        actor_role = d.pop("actor_role")

        ip = d.pop("ip")

        user_agent = d.pop("user_agent")

        action = d.pop("action")

        resource_type = d.pop("resource_type")

        resource_id = d.pop("resource_id")

        params = AuditLogParams.from_dict(d.pop("params"))




        result = AuditLogResult(d.pop("result"))




        created_at = isoparse(d.pop("created_at"))




        tenant_id = d.pop("tenant_id", UNSET)

        audit_log = cls(
            id=id,
            actor_type=actor_type,
            actor_id=actor_id,
            actor_role=actor_role,
            ip=ip,
            user_agent=user_agent,
            action=action,
            resource_type=resource_type,
            resource_id=resource_id,
            params=params,
            result=result,
            created_at=created_at,
            tenant_id=tenant_id,
        )


        audit_log.additional_properties = d
        return audit_log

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
