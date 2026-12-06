from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPolicyTimeWindowUTC")



@_attrs_define
class ModelGatewayPolicyTimeWindowUTC:
    """ 按 UTC 整点小时表示的时间窗 `[start_hour, end_hour)`；`start_hour > end_hour` 表示跨零点区间

        Attributes:
            start_hour (int):
            end_hour (int):
     """

    start_hour: int
    end_hour: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        start_hour = self.start_hour

        end_hour = self.end_hour


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "start_hour": start_hour,
            "end_hour": end_hour,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        start_hour = d.pop("start_hour")

        end_hour = d.pop("end_hour")

        model_gateway_policy_time_window_utc = cls(
            start_hour=start_hour,
            end_hour=end_hour,
        )


        model_gateway_policy_time_window_utc.additional_properties = d
        return model_gateway_policy_time_window_utc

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
