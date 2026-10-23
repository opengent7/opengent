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

from ..models.image_build_settings_platforms_item import ImageBuildSettingsPlatformsItem
from ..models.image_build_settings_scan_min_block_severity import (
    ImageBuildSettingsScanMinBlockSeverity,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ImageBuildSettings")



@_attrs_define
class ImageBuildSettings:
    """ 
        Attributes:
            max_concurrent_per_tenant (int):
            build_timeout_minutes (int):
            total_timeout_minutes (int):
            cpu_cores (int):
            memory_gib (int):
            disk_gib (int):
            max_added_gib (int):
            log_mib (int):
            log_retention_days (int):
            platforms (list[ImageBuildSettingsPlatformsItem]):
            allow_scan_waiver (bool): 平台下限：为 false 时任何租户都不能豁免扫描阻断
            scan_min_block_severity (ImageBuildSettingsScanMinBlockSeverity): 平台下限：租户的阻断阈值不能高于它（NONE 表示允许租户不阻断）
            scan_block_unfixed (bool): 平台下限：为 true 时所有租户都阻断没有修复版本的漏洞
     """

    max_concurrent_per_tenant: int
    build_timeout_minutes: int
    total_timeout_minutes: int
    cpu_cores: int
    memory_gib: int
    disk_gib: int
    max_added_gib: int
    log_mib: int
    log_retention_days: int
    platforms: list[ImageBuildSettingsPlatformsItem]
    allow_scan_waiver: bool
    scan_min_block_severity: ImageBuildSettingsScanMinBlockSeverity
    scan_block_unfixed: bool





    def to_dict(self) -> dict[str, Any]:
        max_concurrent_per_tenant = self.max_concurrent_per_tenant

        build_timeout_minutes = self.build_timeout_minutes

        total_timeout_minutes = self.total_timeout_minutes

        cpu_cores = self.cpu_cores

        memory_gib = self.memory_gib

        disk_gib = self.disk_gib

        max_added_gib = self.max_added_gib

        log_mib = self.log_mib

        log_retention_days = self.log_retention_days

        platforms = []
        for platforms_item_data in self.platforms:
            platforms_item = platforms_item_data.value
            platforms.append(platforms_item)



        allow_scan_waiver = self.allow_scan_waiver

        scan_min_block_severity = self.scan_min_block_severity.value

        scan_block_unfixed = self.scan_block_unfixed


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "max_concurrent_per_tenant": max_concurrent_per_tenant,
            "build_timeout_minutes": build_timeout_minutes,
            "total_timeout_minutes": total_timeout_minutes,
            "cpu_cores": cpu_cores,
            "memory_gib": memory_gib,
            "disk_gib": disk_gib,
            "max_added_gib": max_added_gib,
            "log_mib": log_mib,
            "log_retention_days": log_retention_days,
            "platforms": platforms,
            "allow_scan_waiver": allow_scan_waiver,
            "scan_min_block_severity": scan_min_block_severity,
            "scan_block_unfixed": scan_block_unfixed,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        max_concurrent_per_tenant = d.pop("max_concurrent_per_tenant")

        build_timeout_minutes = d.pop("build_timeout_minutes")

        total_timeout_minutes = d.pop("total_timeout_minutes")

        cpu_cores = d.pop("cpu_cores")

        memory_gib = d.pop("memory_gib")

        disk_gib = d.pop("disk_gib")

        max_added_gib = d.pop("max_added_gib")

        log_mib = d.pop("log_mib")

        log_retention_days = d.pop("log_retention_days")

        platforms = []
        _platforms = d.pop("platforms")
        for platforms_item_data in (_platforms):
            platforms_item = ImageBuildSettingsPlatformsItem(platforms_item_data)



            platforms.append(platforms_item)


        allow_scan_waiver = d.pop("allow_scan_waiver")

        scan_min_block_severity = ImageBuildSettingsScanMinBlockSeverity(d.pop("scan_min_block_severity"))




        scan_block_unfixed = d.pop("scan_block_unfixed")

        image_build_settings = cls(
            max_concurrent_per_tenant=max_concurrent_per_tenant,
            build_timeout_minutes=build_timeout_minutes,
            total_timeout_minutes=total_timeout_minutes,
            cpu_cores=cpu_cores,
            memory_gib=memory_gib,
            disk_gib=disk_gib,
            max_added_gib=max_added_gib,
            log_mib=log_mib,
            log_retention_days=log_retention_days,
            platforms=platforms,
            allow_scan_waiver=allow_scan_waiver,
            scan_min_block_severity=scan_min_block_severity,
            scan_block_unfixed=scan_block_unfixed,
        )

        return image_build_settings

