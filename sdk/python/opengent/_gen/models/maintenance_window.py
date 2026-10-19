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

T = TypeVar("T", bound="MaintenanceWindow")



@_attrs_define
class MaintenanceWindow:
    """ 按租户 default_timezone 解释；days 为窗口开始日（0 为星期日），窗口可以跨午夜。开始时刻包含，结束时刻不包含。

        Attributes:
            days (list[int]):
            start (str):
            duration_minutes (int):
     """

    days: list[int]
    start: str
    duration_minutes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        days = self.days



        start = self.start

        duration_minutes = self.duration_minutes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "days": days,
            "start": start,
            "duration_minutes": duration_minutes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        days = cast(list[int], d.pop("days"))


        start = d.pop("start")

        duration_minutes = d.pop("duration_minutes")

        maintenance_window = cls(
            days=days,
            start=start,
            duration_minutes=duration_minutes,
        )


        maintenance_window.additional_properties = d
        return maintenance_window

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
