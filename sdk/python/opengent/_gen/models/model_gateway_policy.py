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

from ..models.model_gateway_policy_mode import ModelGatewayPolicyMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
  from ..models.model_gateway_policy_conditions import ModelGatewayPolicyConditions





T = TypeVar("T", bound="ModelGatewayPolicy")



@_attrs_define
class ModelGatewayPolicy:
    """ 
        Attributes:
            id (str):
            tenant_id (str):
            name (str):
            enabled (bool):
            priority (int):
            mode (ModelGatewayPolicyMode): `enforce` 命中后实际执行动作；`audit_only` 仅记录元数据指标与日志，不拦截也不改写请求
            conditions (ModelGatewayPolicyConditions): 声明式匹配条件（跨字段逻辑与、数组内逻辑或；无正则、无脚本）
            actions (ModelGatewayPolicyActions): 命中后执行的受控动作；至少配置一项，且 `deny` 不能与其他改写动作同时配置
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            description (Union[Unset, str]):
            created_by (Union[Unset, str]):
     """

    id: str
    tenant_id: str
    name: str
    enabled: bool
    priority: int
    mode: ModelGatewayPolicyMode
    conditions: 'ModelGatewayPolicyConditions'
    actions: 'ModelGatewayPolicyActions'
    created_at: datetime.datetime
    updated_at: datetime.datetime
    description: Union[Unset, str] = UNSET
    created_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        from ..models.model_gateway_policy_conditions import (
          ModelGatewayPolicyConditions,
        )
        id = self.id

        tenant_id = self.tenant_id

        name = self.name

        enabled = self.enabled

        priority = self.priority

        mode = self.mode.value

        conditions = self.conditions.to_dict()

        actions = self.actions.to_dict()

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        description = self.description

        created_by = self.created_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "tenant_id": tenant_id,
            "name": name,
            "enabled": enabled,
            "priority": priority,
            "mode": mode,
            "conditions": conditions,
            "actions": actions,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if created_by is not UNSET:
            field_dict["created_by"] = created_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        from ..models.model_gateway_policy_conditions import (
          ModelGatewayPolicyConditions,
        )
        d = dict(src_dict)
        id = d.pop("id")

        tenant_id = d.pop("tenant_id")

        name = d.pop("name")

        enabled = d.pop("enabled")

        priority = d.pop("priority")

        mode = ModelGatewayPolicyMode(d.pop("mode"))




        conditions = ModelGatewayPolicyConditions.from_dict(d.pop("conditions"))




        actions = ModelGatewayPolicyActions.from_dict(d.pop("actions"))




        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        description = d.pop("description", UNSET)

        created_by = d.pop("created_by", UNSET)

        model_gateway_policy = cls(
            id=id,
            tenant_id=tenant_id,
            name=name,
            enabled=enabled,
            priority=priority,
            mode=mode,
            conditions=conditions,
            actions=actions,
            created_at=created_at,
            updated_at=updated_at,
            description=description,
            created_by=created_by,
        )


        model_gateway_policy.additional_properties = d
        return model_gateway_policy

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
