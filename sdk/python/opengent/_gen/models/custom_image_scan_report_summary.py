from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="CustomImageScanReportSummary")



@_attrs_define
class CustomImageScanReportSummary:
    """ `added` / `base` 是新增层与基础层按严重级别的数量；`blocking` 是触发阻断的新增层漏洞数；`policy` 是判定时的有效策略；
    `db_stale` 表示漏洞库超过 7 天没有更新；`java_db` 为 false 时 jar / war 等没有扫描；扫描失败时 `error` 为原因。

     """

    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        
        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        custom_image_scan_report_summary = cls(
        )


        custom_image_scan_report_summary.additional_properties = d
        return custom_image_scan_report_summary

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
