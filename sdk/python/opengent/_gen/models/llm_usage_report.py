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

from ..models.llm_usage_report_group_by import LlmUsageReportGroupBy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.llm_usage_cost import LlmUsageCost
  from ..models.llm_usage_metrics import LlmUsageMetrics
  from ..models.llm_usage_report_row import LlmUsageReportRow





T = TypeVar("T", bound="LlmUsageReport")



@_attrs_define
class LlmUsageReport:
    """ 
        Attributes:
            group_by (LlmUsageReportGroupBy):
            from_ (datetime.date):
            to (datetime.date):
            tz (str):
            cost_visible (bool): 是否返回了估算费用
            items (list['LlmUsageReportRow']):
            totals (LlmUsageMetrics): 一组 LLM 请求的合计。Token 来自报告了用量的请求（`usage_reported_count` 条）与失败切换中被替换、报告了用量的上游尝试
                （归属该尝试的连接），其余的 Token 未知（不是 0）。
            total_cost (Union[Unset, LlmUsageCost]): 内部估算费用（对所有可见范围角色返回，不用于结算）：统一为美元（USD）。
            next_page_token (Union[Unset, str]): 下一页游标；没有下一页时省略
     """

    group_by: LlmUsageReportGroupBy
    from_: datetime.date
    to: datetime.date
    tz: str
    cost_visible: bool
    items: list['LlmUsageReportRow']
    totals: 'LlmUsageMetrics'
    total_cost: Union[Unset, 'LlmUsageCost'] = UNSET
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_metrics import LlmUsageMetrics
        from ..models.llm_usage_report_row import LlmUsageReportRow
        group_by = self.group_by.value

        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        tz = self.tz

        cost_visible = self.cost_visible

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        totals = self.totals.to_dict()

        total_cost: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.total_cost, Unset):
            total_cost = self.total_cost.to_dict()

        next_page_token = self.next_page_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "group_by": group_by,
            "from": from_,
            "to": to,
            "tz": tz,
            "cost_visible": cost_visible,
            "items": items,
            "totals": totals,
        })
        if total_cost is not UNSET:
            field_dict["total_cost"] = total_cost
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_usage_cost import LlmUsageCost
        from ..models.llm_usage_metrics import LlmUsageMetrics
        from ..models.llm_usage_report_row import LlmUsageReportRow
        d = dict(src_dict)
        group_by = LlmUsageReportGroupBy(d.pop("group_by"))




        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        tz = d.pop("tz")

        cost_visible = d.pop("cost_visible")

        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = LlmUsageReportRow.from_dict(items_item_data)



            items.append(items_item)


        totals = LlmUsageMetrics.from_dict(d.pop("totals"))




        _total_cost = d.pop("total_cost", UNSET)
        total_cost: Union[Unset, LlmUsageCost]
        if isinstance(_total_cost,  Unset):
            total_cost = UNSET
        else:
            total_cost = LlmUsageCost.from_dict(_total_cost)




        next_page_token = d.pop("next_page_token", UNSET)

        llm_usage_report = cls(
            group_by=group_by,
            from_=from_,
            to=to,
            tz=tz,
            cost_visible=cost_visible,
            items=items,
            totals=totals,
            total_cost=total_cost,
            next_page_token=next_page_token,
        )


        llm_usage_report.additional_properties = d
        return llm_usage_report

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
