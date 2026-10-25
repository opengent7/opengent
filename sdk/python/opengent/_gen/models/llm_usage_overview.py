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
  from ..models.llm_usage_day import LlmUsageDay
  from ..models.llm_usage_metrics import LlmUsageMetrics





T = TypeVar("T", bound="LlmUsageOverview")



@_attrs_define
class LlmUsageOverview:
    """ 
        Attributes:
            from_ (datetime.date):
            to (datetime.date):
            tz (str):
            cost_visible (bool):
            totals (LlmUsageMetrics): 一组 LLM 请求的合计。Token 来自报告了用量的请求（`usage_reported_count` 条）与失败切换中被替换、报告了用量的上游尝试
                （归属该尝试的连接），其余的 Token 未知（不是 0）。
            daily (list['LlmUsageDay']):
            total_cost (Union[Unset, LlmUsageCost]): 内部估算费用（对所有可见范围角色返回，不用于结算）：统一为美元（USD）。
     """

    from_: datetime.date
    to: datetime.date
    tz: str
    cost_visible: bool
    totals: 'LlmUsageMetrics'
    daily: list['LlmUsageDay']
    total_cost: Union[Unset, 'LlmUsageCost'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_day import LlmUsageDay
        from ..models.llm_usage_metrics import LlmUsageMetrics
        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        tz = self.tz

        cost_visible = self.cost_visible

        totals = self.totals.to_dict()

        daily = []
        for daily_item_data in self.daily:
            daily_item = daily_item_data.to_dict()
            daily.append(daily_item)



        total_cost: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.total_cost, Unset):
            total_cost = self.total_cost.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "from": from_,
            "to": to,
            "tz": tz,
            "cost_visible": cost_visible,
            "totals": totals,
            "daily": daily,
        })
        if total_cost is not UNSET:
            field_dict["total_cost"] = total_cost

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_day import LlmUsageDay
        from ..models.llm_usage_metrics import LlmUsageMetrics
        d = dict(src_dict)
        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        tz = d.pop("tz")

        cost_visible = d.pop("cost_visible")

        totals = LlmUsageMetrics.from_dict(d.pop("totals"))




        daily = []
        _daily = d.pop("daily")
        for daily_item_data in (_daily):
            daily_item = LlmUsageDay.from_dict(daily_item_data)



            daily.append(daily_item)


        _total_cost = d.pop("total_cost", UNSET)
        total_cost: Union[Unset, LlmUsageCost]
        if isinstance(_total_cost,  Unset):
            total_cost = UNSET
        else:
            total_cost = LlmUsageCost.from_dict(_total_cost)




        llm_usage_overview = cls(
            from_=from_,
            to=to,
            tz=tz,
            cost_visible=cost_visible,
            totals=totals,
            daily=daily,
            total_cost=total_cost,
        )


        llm_usage_overview.additional_properties = d
        return llm_usage_overview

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
