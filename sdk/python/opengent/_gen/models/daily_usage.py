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

T = TypeVar("T", bound="DailyUsage")



@_attrs_define
class DailyUsage:
    """ 
        Attributes:
            date (datetime.date):
            instance_running_seconds (float):
            vcpu_seconds (float):
            memory_gib_seconds (float):
            storage_gib_hours (float):
            wake_count (float):
            wake_duration_ms (float): 当日成功唤醒操作的耗时总和（毫秒）
            wake_duration_count (int): 当日有耗时数据的成功唤醒次数；为零时平均耗时未知
            wake_failed_count (Union[Unset, int]): 当日结束且非用户取消（`status=failed` 且 `error_code<>CANCELLED`）的唤醒失败次数；缺省为 0
                Default: 0.
     """

    date: datetime.date
    instance_running_seconds: float
    vcpu_seconds: float
    memory_gib_seconds: float
    storage_gib_hours: float
    wake_count: float
    wake_duration_ms: float
    wake_duration_count: int
    wake_failed_count: Union[Unset, int] = 0
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        date = self.date.isoformat()

        instance_running_seconds = self.instance_running_seconds

        vcpu_seconds = self.vcpu_seconds

        memory_gib_seconds = self.memory_gib_seconds

        storage_gib_hours = self.storage_gib_hours

        wake_count = self.wake_count

        wake_duration_ms = self.wake_duration_ms

        wake_duration_count = self.wake_duration_count

        wake_failed_count = self.wake_failed_count


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "date": date,
            "instance_running_seconds": instance_running_seconds,
            "vcpu_seconds": vcpu_seconds,
            "memory_gib_seconds": memory_gib_seconds,
            "storage_gib_hours": storage_gib_hours,
            "wake_count": wake_count,
            "wake_duration_ms": wake_duration_ms,
            "wake_duration_count": wake_duration_count,
        })
        if wake_failed_count is not UNSET:
            field_dict["wake_failed_count"] = wake_failed_count

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        date = isoparse(d.pop("date")).date()




        instance_running_seconds = d.pop("instance_running_seconds")

        vcpu_seconds = d.pop("vcpu_seconds")

        memory_gib_seconds = d.pop("memory_gib_seconds")

        storage_gib_hours = d.pop("storage_gib_hours")

        wake_count = d.pop("wake_count")

        wake_duration_ms = d.pop("wake_duration_ms")

        wake_duration_count = d.pop("wake_duration_count")

        wake_failed_count = d.pop("wake_failed_count", UNSET)

        daily_usage = cls(
            date=date,
            instance_running_seconds=instance_running_seconds,
            vcpu_seconds=vcpu_seconds,
            memory_gib_seconds=memory_gib_seconds,
            storage_gib_hours=storage_gib_hours,
            wake_count=wake_count,
            wake_duration_ms=wake_duration_ms,
            wake_duration_count=wake_duration_count,
            wake_failed_count=wake_failed_count,
        )


        daily_usage.additional_properties = d
        return daily_usage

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
