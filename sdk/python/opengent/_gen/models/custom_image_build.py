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

from ..models.custom_image_build_platform import CustomImageBuildPlatform
from ..models.custom_image_build_scan_status import CustomImageBuildScanStatus
from ..models.custom_image_build_status import CustomImageBuildStatus
from ..models.custom_image_build_trigger import CustomImageBuildTrigger
from ..models.custom_image_build_verification_status import (
  CustomImageBuildVerificationStatus,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_build_scan_summary import CustomImageBuildScanSummary





T = TypeVar("T", bound="CustomImageBuild")



@_attrs_define
class CustomImageBuild:
    """ 
        Attributes:
            id (str):
            custom_image_id (str):
            revision (int):
            runtime_version_id (str):
            base_image_ref (str): 构建所基于的 Runtime 镜像（按 digest 固定）
            platform (CustomImageBuildPlatform):
            trigger (CustomImageBuildTrigger):
            status (CustomImageBuildStatus): `built` 表示产物已推送到仓库的 staging 标签（`image_ref` 按 digest），等待扫描与验证后才变为 `succeeded`。
            error_code (str): 失败原因：`BUILD_TIMEOUT`、`BUILD_FAILED`（构建命令失败）、`PREPARE_FAILED`、`PUBLISH_FAILED`、`BUILDER_LOST`
                （构建机失联）、`QUOTA_EXCEEDED`（本月构建分钟用尽）、`IMAGE_BASE_MODIFIED`（产物没有以基础镜像的层开头）、
                `IMAGE_TOO_LARGE`。
            error (str):
            image_ref (str): 产物镜像（按 digest）；未成功时为空
            added_bytes (int): 新增层合计（压缩后）
            scan_status (CustomImageBuildScanStatus):
            scan_summary (CustomImageBuildScanSummary):
            verification_status (CustomImageBuildVerificationStatus):
            stripped_files (list[str]): 规范化时去掉 setuid / setgid 位或文件能力的文件
            log_bytes (int):
            log_truncated (bool):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]):
            build_seconds (Union[Unset, int]): 构建耗时（秒，派发到结束），手动与修订触发的构建计入每月构建分钟配额
            started_at (Union[Unset, datetime.datetime]):
            finished_at (Union[Unset, datetime.datetime]):
            created_by (Union[Unset, str]):
     """

    id: str
    custom_image_id: str
    revision: int
    runtime_version_id: str
    base_image_ref: str
    platform: CustomImageBuildPlatform
    trigger: CustomImageBuildTrigger
    status: CustomImageBuildStatus
    error_code: str
    error: str
    image_ref: str
    added_bytes: int
    scan_status: CustomImageBuildScanStatus
    scan_summary: 'CustomImageBuildScanSummary'
    verification_status: CustomImageBuildVerificationStatus
    stripped_files: list[str]
    log_bytes: int
    log_truncated: bool
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    build_seconds: Union[Unset, int] = UNSET
    started_at: Union[Unset, datetime.datetime] = UNSET
    finished_at: Union[Unset, datetime.datetime] = UNSET
    created_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_build_scan_summary import CustomImageBuildScanSummary
        id = self.id

        custom_image_id = self.custom_image_id

        revision = self.revision

        runtime_version_id = self.runtime_version_id

        base_image_ref = self.base_image_ref

        platform = self.platform.value

        trigger = self.trigger.value

        status = self.status.value

        error_code = self.error_code

        error = self.error

        image_ref = self.image_ref

        added_bytes = self.added_bytes

        scan_status = self.scan_status.value

        scan_summary = self.scan_summary.to_dict()

        verification_status = self.verification_status.value

        stripped_files = self.stripped_files



        log_bytes = self.log_bytes

        log_truncated = self.log_truncated

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id

        build_seconds = self.build_seconds

        started_at: Union[Unset, str] = UNSET
        if not isinstance(self.started_at, Unset):
            started_at = self.started_at.isoformat()

        finished_at: Union[Unset, str] = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()

        created_by = self.created_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "custom_image_id": custom_image_id,
            "revision": revision,
            "runtime_version_id": runtime_version_id,
            "base_image_ref": base_image_ref,
            "platform": platform,
            "trigger": trigger,
            "status": status,
            "error_code": error_code,
            "error": error,
            "image_ref": image_ref,
            "added_bytes": added_bytes,
            "scan_status": scan_status,
            "scan_summary": scan_summary,
            "verification_status": verification_status,
            "stripped_files": stripped_files,
            "log_bytes": log_bytes,
            "log_truncated": log_truncated,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if build_seconds is not UNSET:
            field_dict["build_seconds"] = build_seconds
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at
        if created_by is not UNSET:
            field_dict["created_by"] = created_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_build_scan_summary import CustomImageBuildScanSummary
        d = dict(src_dict)
        id = d.pop("id")

        custom_image_id = d.pop("custom_image_id")

        revision = d.pop("revision")

        runtime_version_id = d.pop("runtime_version_id")

        base_image_ref = d.pop("base_image_ref")

        platform = CustomImageBuildPlatform(d.pop("platform"))




        trigger = CustomImageBuildTrigger(d.pop("trigger"))




        status = CustomImageBuildStatus(d.pop("status"))




        error_code = d.pop("error_code")

        error = d.pop("error")

        image_ref = d.pop("image_ref")

        added_bytes = d.pop("added_bytes")

        scan_status = CustomImageBuildScanStatus(d.pop("scan_status"))




        scan_summary = CustomImageBuildScanSummary.from_dict(d.pop("scan_summary"))




        verification_status = CustomImageBuildVerificationStatus(d.pop("verification_status"))




        stripped_files = cast(list[str], d.pop("stripped_files"))


        log_bytes = d.pop("log_bytes")

        log_truncated = d.pop("log_truncated")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        build_seconds = d.pop("build_seconds", UNSET)

        _started_at = d.pop("started_at", UNSET)
        started_at: Union[Unset, datetime.datetime]
        if isinstance(_started_at,  Unset):
            started_at = UNSET
        else:
            started_at = isoparse(_started_at)




        _finished_at = d.pop("finished_at", UNSET)
        finished_at: Union[Unset, datetime.datetime]
        if isinstance(_finished_at,  Unset):
            finished_at = UNSET
        else:
            finished_at = isoparse(_finished_at)




        created_by = d.pop("created_by", UNSET)

        custom_image_build = cls(
            id=id,
            custom_image_id=custom_image_id,
            revision=revision,
            runtime_version_id=runtime_version_id,
            base_image_ref=base_image_ref,
            platform=platform,
            trigger=trigger,
            status=status,
            error_code=error_code,
            error=error,
            image_ref=image_ref,
            added_bytes=added_bytes,
            scan_status=scan_status,
            scan_summary=scan_summary,
            verification_status=verification_status,
            stripped_files=stripped_files,
            log_bytes=log_bytes,
            log_truncated=log_truncated,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
            build_seconds=build_seconds,
            started_at=started_at,
            finished_at=finished_at,
            created_by=created_by,
        )


        custom_image_build.additional_properties = d
        return custom_image_build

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
