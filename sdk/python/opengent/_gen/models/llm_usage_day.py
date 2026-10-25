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

if TYPE_CHECKING:
  from ..models.llm_usage_cost import LlmUsageCost
  from ..models.llm_usage_metrics import LlmUsageMetrics





T = TypeVar("T", bound="LlmUsageDay")



@_attrs_define
class LlmUsageDay:
    """ 
        Attributes:
            date (datetime.date):
            metrics (LlmUsageMetrics): 一组 LLM 请求的合计。Token 来自报告了用量的请求（`usage_reported_count` 条）与失败切换中被替换、报告了用量的上游尝试
                （归属该尝试的连接），其余的 Token 未知（不是 0）。
            cost (Union[Unset, LlmUsageCost]): 内部估算费用（对所有可见范围角色返回，不用于结算）：统一为美元（USD）。
     """

    date: datetime.date
    metrics: 'LlmUsageMetrics'
    cost: Union[Unset, 'LlmUsageCost'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_metrics import LlmUsageMetrics
        date = self.date.isoformat()

        metrics = self.metrics.to_dict()

        cost: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.cost, Unset):
            cost = self.cost.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "date": date,
            "metrics": metrics,
        })
        if cost is not UNSET:
            field_dict["cost"] = cost

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_metrics import LlmUsageMetrics
        d = dict(src_dict)
        date = isoparse(d.pop("date")).date()




        metrics = LlmUsageMetrics.from_dict(d.pop("metrics"))




        _cost = d.pop("cost", UNSET)
        cost: Union[Unset, LlmUsageCost]
        if isinstance(_cost,  Unset):
            cost = UNSET
        else:
            cost = LlmUsageCost.from_dict(_cost)




        llm_usage_day = cls(
            date=date,
            metrics=metrics,
            cost=cost,
        )


        llm_usage_day.additional_properties = d
        return llm_usage_day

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
