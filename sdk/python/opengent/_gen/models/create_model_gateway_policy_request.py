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

from ..models.model_gateway_policy_mode import ModelGatewayPolicyMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
  from ..models.model_gateway_policy_conditions import ModelGatewayPolicyConditions





T = TypeVar("T", bound="CreateModelGatewayPolicyRequest")



@_attrs_define
class CreateModelGatewayPolicyRequest:
    """ 
        Attributes:
            name (str):
            actions (ModelGatewayPolicyActions): 命中后执行的受控动作；至少配置一项，且 `deny` 不能与其他改写动作同时配置
            description (Union[Unset, str]):
            enabled (Union[Unset, bool]):  Default: True.
            priority (Union[Unset, int]):  Default: 100.
            mode (Union[Unset, ModelGatewayPolicyMode]): `enforce` 命中后实际执行动作；`audit_only` 仅记录元数据指标与日志，不拦截也不改写请求
            conditions (Union[Unset, ModelGatewayPolicyConditions]): 声明式匹配条件（跨字段逻辑与、数组内逻辑或；无正则、无脚本）
     """

    name: str
    actions: 'ModelGatewayPolicyActions'
    description: Union[Unset, str] = UNSET
    enabled: Union[Unset, bool] = True
    priority: Union[Unset, int] = 100
    mode: Union[Unset, ModelGatewayPolicyMode] = UNSET
    conditions: Union[Unset, 'ModelGatewayPolicyConditions'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        from ..models.model_gateway_policy_conditions import (
          ModelGatewayPolicyConditions,
        )
        name = self.name

        actions = self.actions.to_dict()

        description = self.description

        enabled = self.enabled

        priority = self.priority

        mode: Union[Unset, str] = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value


        conditions: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.conditions, Unset):
            conditions = self.conditions.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "actions": actions,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if priority is not UNSET:
            field_dict["priority"] = priority
        if mode is not UNSET:
            field_dict["mode"] = mode
        if conditions is not UNSET:
            field_dict["conditions"] = conditions

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        from ..models.model_gateway_policy_conditions import (
          ModelGatewayPolicyConditions,
        )
        d = dict(src_dict)
        name = d.pop("name")

        actions = ModelGatewayPolicyActions.from_dict(d.pop("actions"))




        description = d.pop("description", UNSET)

        enabled = d.pop("enabled", UNSET)

        priority = d.pop("priority", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: Union[Unset, ModelGatewayPolicyMode]
        if isinstance(_mode,  Unset):
            mode = UNSET
        else:
            mode = ModelGatewayPolicyMode(_mode)




        _conditions = d.pop("conditions", UNSET)
        conditions: Union[Unset, ModelGatewayPolicyConditions]
        if isinstance(_conditions,  Unset):
            conditions = UNSET
        else:
            conditions = ModelGatewayPolicyConditions.from_dict(_conditions)




        create_model_gateway_policy_request = cls(
            name=name,
            actions=actions,
            description=description,
            enabled=enabled,
            priority=priority,
            mode=mode,
            conditions=conditions,
        )


        create_model_gateway_policy_request.additional_properties = d
        return create_model_gateway_policy_request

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
