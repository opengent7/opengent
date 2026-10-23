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

from ..models.custom_image_scan_report_scan_status import (
  CustomImageScanReportScanStatus,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_scan_report_summary import CustomImageScanReportSummary
  from ..models.custom_image_scan_waiver import CustomImageScanWaiver
  from ..models.custom_image_vulnerability import CustomImageVulnerability





T = TypeVar("T", bound="CustomImageScanReport")



@_attrs_define
class CustomImageScanReport:
    """ 
        Attributes:
            build_id (str):
            scan_status (CustomImageScanReportScanStatus):
            scan_db_version (str): 漏洞库的更新时间
            summary (CustomImageScanReportSummary): `added` / `base` 是新增层与基础层按严重级别的数量；`blocking` 是触发阻断的新增层漏洞数；`policy`
                是判定时的有效策略；
                `db_stale` 表示漏洞库超过 7 天没有更新；`java_db` 为 false 时 jar / war 等没有扫描；扫描失败时 `error` 为原因。
            total (int):
            truncated (bool):
            vulnerabilities (list['CustomImageVulnerability']):
            scanned_at (Union[Unset, datetime.datetime]):
            waiver (Union[Unset, CustomImageScanWaiver]):
     """

    build_id: str
    scan_status: CustomImageScanReportScanStatus
    scan_db_version: str
    summary: 'CustomImageScanReportSummary'
    total: int
    truncated: bool
    vulnerabilities: list['CustomImageVulnerability']
    scanned_at: Union[Unset, datetime.datetime] = UNSET
    waiver: Union[Unset, 'CustomImageScanWaiver'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_scan_report_summary import (
          CustomImageScanReportSummary,
        )
        from ..models.custom_image_scan_waiver import CustomImageScanWaiver
        from ..models.custom_image_vulnerability import CustomImageVulnerability
        build_id = self.build_id

        scan_status = self.scan_status.value

        scan_db_version = self.scan_db_version

        summary = self.summary.to_dict()

        total = self.total

        truncated = self.truncated

        vulnerabilities = []
        for vulnerabilities_item_data in self.vulnerabilities:
            vulnerabilities_item = vulnerabilities_item_data.to_dict()
            vulnerabilities.append(vulnerabilities_item)



        scanned_at: Union[Unset, str] = UNSET
        if not isinstance(self.scanned_at, Unset):
            scanned_at = self.scanned_at.isoformat()

        waiver: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.waiver, Unset):
            waiver = self.waiver.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "build_id": build_id,
            "scan_status": scan_status,
            "scan_db_version": scan_db_version,
            "summary": summary,
            "total": total,
            "truncated": truncated,
            "vulnerabilities": vulnerabilities,
        })
        if scanned_at is not UNSET:
            field_dict["scanned_at"] = scanned_at
        if waiver is not UNSET:
            field_dict["waiver"] = waiver

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_scan_report_summary import (
          CustomImageScanReportSummary,
        )
        from ..models.custom_image_scan_waiver import CustomImageScanWaiver
        from ..models.custom_image_vulnerability import CustomImageVulnerability
        d = dict(src_dict)
        build_id = d.pop("build_id")

        scan_status = CustomImageScanReportScanStatus(d.pop("scan_status"))




        scan_db_version = d.pop("scan_db_version")

        summary = CustomImageScanReportSummary.from_dict(d.pop("summary"))




        total = d.pop("total")

        truncated = d.pop("truncated")

        vulnerabilities = []
        _vulnerabilities = d.pop("vulnerabilities")
        for vulnerabilities_item_data in (_vulnerabilities):
            vulnerabilities_item = CustomImageVulnerability.from_dict(vulnerabilities_item_data)



            vulnerabilities.append(vulnerabilities_item)


        _scanned_at = d.pop("scanned_at", UNSET)
        scanned_at: Union[Unset, datetime.datetime]
        if isinstance(_scanned_at,  Unset):
            scanned_at = UNSET
        else:
            scanned_at = isoparse(_scanned_at)




        _waiver = d.pop("waiver", UNSET)
        waiver: Union[Unset, CustomImageScanWaiver]
        if isinstance(_waiver,  Unset):
            waiver = UNSET
        else:
            waiver = CustomImageScanWaiver.from_dict(_waiver)




        custom_image_scan_report = cls(
            build_id=build_id,
            scan_status=scan_status,
            scan_db_version=scan_db_version,
            summary=summary,
            total=total,
            truncated=truncated,
            vulnerabilities=vulnerabilities,
            scanned_at=scanned_at,
            waiver=waiver,
        )


        custom_image_scan_report.additional_properties = d
        return custom_image_scan_report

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
