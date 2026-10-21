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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.llm_cost_total import LlmCostTotal





T = TypeVar("T", bound="LlmUsageCost")



@_attrs_define
class LlmUsageCost:
    """ 内部估算费用（只对租户管理员与超级管理员返回，不用于结算）：按币种分列，不同币种不相加。

        Attributes:
            estimated (list['LlmCostTotal']):
            unpriced_request_count (int): 没有估算费用的请求（没有价格、没有报告用量、缺少缓存价格或代换路径），费用未知
     """

    estimated: list['LlmCostTotal']
    unpriced_request_count: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_cost_total import LlmCostTotal
        estimated = []
        for estimated_item_data in self.estimated:
            estimated_item = estimated_item_data.to_dict()
            estimated.append(estimated_item)



        unpriced_request_count = self.unpriced_request_count


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "estimated": estimated,
            "unpriced_request_count": unpriced_request_count,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_cost_total import LlmCostTotal
        d = dict(src_dict)
        estimated = []
        _estimated = d.pop("estimated")
        for estimated_item_data in (_estimated):
            estimated_item = LlmCostTotal.from_dict(estimated_item_data)



            estimated.append(estimated_item)


        unpriced_request_count = d.pop("unpriced_request_count")

        llm_usage_cost = cls(
            estimated=estimated,
            unpriced_request_count=unpriced_request_count,
        )


        llm_usage_cost.additional_properties = d
        return llm_usage_cost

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
