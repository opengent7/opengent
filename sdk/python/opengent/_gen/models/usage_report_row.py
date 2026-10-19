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
  from ..models.usage_metrics import UsageMetrics





T = TypeVar("T", bound="UsageReportRow")



@_attrs_define
class UsageReportRow:
    """ 
        Attributes:
            key (str): 分组的 ID（实例规格时为规格的 key）；没有执行目标的记录为空字符串
            label (str): 显示名（项目名、成员姓名或邮箱、实例名、机器名）；对象已删除时为 ID
            metrics (UsageMetrics):
     """

    key: str
    label: str
    metrics: 'UsageMetrics'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.usage_metrics import UsageMetrics
        key = self.key

        label = self.label

        metrics = self.metrics.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "key": key,
            "label": label,
            "metrics": metrics,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.usage_metrics import UsageMetrics
        d = dict(src_dict)
        key = d.pop("key")

        label = d.pop("label")

        metrics = UsageMetrics.from_dict(d.pop("metrics"))




        usage_report_row = cls(
            key=key,
            label=label,
            metrics=metrics,
        )


        usage_report_row.additional_properties = d
        return usage_report_row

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
