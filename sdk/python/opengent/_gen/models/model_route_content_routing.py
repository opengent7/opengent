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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_content_rule import ModelRouteContentRule
  from ..models.model_route_decision_model import ModelRouteDecisionModel





T = TypeVar("T", bound="ModelRouteContentRouting")



@_attrs_define
class ModelRouteContentRouting:
    """ 路由组可选的内容路由策略（需租户开启 `model_gateway_content_routing` 才生效；生效时与 D-085 有状态 continuation 互斥）。

        Attributes:
            rules (Union[Unset, list['ModelRouteContentRule']]):
            decision_model (Union[Unset, ModelRouteDecisionModel]):
                可选的决策模型配置（D-122）：限定本租户已授权给该项目的自有原生连接（排除外部后端），决策调用独立记账、不落盘回合判定。
     """

    rules: Union[Unset, list['ModelRouteContentRule']] = UNSET
    decision_model: Union[Unset, 'ModelRouteDecisionModel'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_content_rule import ModelRouteContentRule
        from ..models.model_route_decision_model import ModelRouteDecisionModel
        rules: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.rules, Unset):
            rules = []
            for rules_item_data in self.rules:
                rules_item = rules_item_data.to_dict()
                rules.append(rules_item)



        decision_model: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.decision_model, Unset):
            decision_model = self.decision_model.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if rules is not UNSET:
            field_dict["rules"] = rules
        if decision_model is not UNSET:
            field_dict["decision_model"] = decision_model

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_content_rule import ModelRouteContentRule
        from ..models.model_route_decision_model import ModelRouteDecisionModel
        d = dict(src_dict)
        rules = []
        _rules = d.pop("rules", UNSET)
        for rules_item_data in (_rules or []):
            rules_item = ModelRouteContentRule.from_dict(rules_item_data)



            rules.append(rules_item)


        _decision_model = d.pop("decision_model", UNSET)
        decision_model: Union[Unset, ModelRouteDecisionModel]
        if isinstance(_decision_model,  Unset):
            decision_model = UNSET
        else:
            decision_model = ModelRouteDecisionModel.from_dict(_decision_model)




        model_route_content_routing = cls(
            rules=rules,
            decision_model=decision_model,
        )


        model_route_content_routing.additional_properties = d
        return model_route_content_routing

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
