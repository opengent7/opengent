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

from ..models.usage_report_group_by import UsageReportGroupBy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.usage_metrics import UsageMetrics
  from ..models.usage_report_row import UsageReportRow





T = TypeVar("T", bound="UsageReport")



@_attrs_define
class UsageReport:
    """ 
        Example:
            {'group_by': 'project', 'from': '2026-10-01', 'to': '2026-10-31', 'tz': 'Asia/Shanghai', 'items': [{'key':
                'prj_01j9z3k6x8q2w5e7r9t1y3u5i7', 'label': 'Backend', 'metrics': {'instance_running_seconds': 864000,
                'vcpu_seconds': 1728000, 'memory_gib_seconds': 3456000, 'storage_gib_hours': 4800, 'wake_count': 42,
                'snapshot_storage_gib_hours': 1200, 'image_build_seconds': 1800, 'image_storage_gib_hours': 300}}], 'totals':
                {'instance_running_seconds': 864000, 'vcpu_seconds': 1728000, 'memory_gib_seconds': 3456000,
                'storage_gib_hours': 4800, 'wake_count': 42, 'snapshot_storage_gib_hours': 1200, 'image_build_seconds': 1800,
                'image_storage_gib_hours': 300}}

        Attributes:
            group_by (UsageReportGroupBy):
            from_ (datetime.date):
            to (datetime.date):
            tz (str):
            items (list['UsageReportRow']):
            totals (UsageMetrics):
            next_page_token (Union[Unset, str]): 下一页游标；没有下一页时省略
     """

    group_by: UsageReportGroupBy
    from_: datetime.date
    to: datetime.date
    tz: str
    items: list['UsageReportRow']
    totals: 'UsageMetrics'
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.usage_metrics import UsageMetrics
        from ..models.usage_report_row import UsageReportRow
        group_by = self.group_by.value

        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        tz = self.tz

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        totals = self.totals.to_dict()

        next_page_token = self.next_page_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "group_by": group_by,
            "from": from_,
            "to": to,
            "tz": tz,
            "items": items,
            "totals": totals,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.usage_metrics import UsageMetrics
        from ..models.usage_report_row import UsageReportRow
        d = dict(src_dict)
        group_by = UsageReportGroupBy(d.pop("group_by"))




        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        tz = d.pop("tz")

        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = UsageReportRow.from_dict(items_item_data)



            items.append(items_item)


        totals = UsageMetrics.from_dict(d.pop("totals"))




        next_page_token = d.pop("next_page_token", UNSET)

        usage_report = cls(
            group_by=group_by,
            from_=from_,
            to=to,
            tz=tz,
            items=items,
            totals=totals,
            next_page_token=next_page_token,
        )


        usage_report.additional_properties = d
        return usage_report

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
