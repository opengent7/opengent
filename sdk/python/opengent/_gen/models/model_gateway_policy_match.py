from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_gateway_policy_mode import ModelGatewayPolicyMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions





T = TypeVar("T", bound="ModelGatewayPolicyMatch")



@_attrs_define
class ModelGatewayPolicyMatch:
    """ 
        Attributes:
            policy_id (str):
            name (str):
            priority (int):
            mode (ModelGatewayPolicyMode): `enforce` 命中后实际执行动作；`audit_only` 仅记录元数据指标与日志，不拦截也不改写请求
            actions (ModelGatewayPolicyActions): 命中后执行的受控动作；至少配置一项，且 `deny` 不能与其他改写动作同时配置
     """

    policy_id: str
    name: str
    priority: int
    mode: ModelGatewayPolicyMode
    actions: 'ModelGatewayPolicyActions'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        policy_id = self.policy_id

        name = self.name

        priority = self.priority

        mode = self.mode.value

        actions = self.actions.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "policy_id": policy_id,
            "name": name,
            "priority": priority,
            "mode": mode,
            "actions": actions,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_policy_actions import ModelGatewayPolicyActions
        d = dict(src_dict)
        policy_id = d.pop("policy_id")

        name = d.pop("name")

        priority = d.pop("priority")

        mode = ModelGatewayPolicyMode(d.pop("mode"))




        actions = ModelGatewayPolicyActions.from_dict(d.pop("actions"))




        model_gateway_policy_match = cls(
            policy_id=policy_id,
            name=name,
            priority=priority,
            mode=mode,
            actions=actions,
        )


        model_gateway_policy_match.additional_properties = d
        return model_gateway_policy_match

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
