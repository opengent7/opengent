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

from ..models.platform_image_build_platform import PlatformImageBuildPlatform
from ..models.platform_image_build_scan_status import PlatformImageBuildScanStatus
from ..models.platform_image_build_status import PlatformImageBuildStatus
from ..models.platform_image_build_trigger import PlatformImageBuildTrigger
from ..models.platform_image_build_verification_status import (
    PlatformImageBuildVerificationStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformImageBuild")



@_attrs_define
class PlatformImageBuild:
    """ 跨租户构建队列中的一项（只含元数据）

        Attributes:
            id (str):
            tenant_id (str):
            tenant_slug (str):
            tenant_name (str):
            custom_image_id (str):
            custom_image_key (str):
            custom_image_name (str):
            revision (int):
            runtime_version_id (str):
            runtime_version (str):
            platform (PlatformImageBuildPlatform):
            trigger (PlatformImageBuildTrigger):
            status (PlatformImageBuildStatus):
            error_code (str):
            scan_status (PlatformImageBuildScanStatus):
            verification_status (PlatformImageBuildVerificationStatus):
            added_bytes (int):
            build_seconds (int):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]): 项目自用镜像所在的项目
            builder_target_id (Union[Unset, str]): 构建机所在的机器（派发后才有）
            builder_target_name (Union[Unset, str]):
            builder_node_id (Union[Unset, str]):
            started_at (Union[Unset, datetime.datetime]):
            finished_at (Union[Unset, datetime.datetime]):
     """

    id: str
    tenant_id: str
    tenant_slug: str
    tenant_name: str
    custom_image_id: str
    custom_image_key: str
    custom_image_name: str
    revision: int
    runtime_version_id: str
    runtime_version: str
    platform: PlatformImageBuildPlatform
    trigger: PlatformImageBuildTrigger
    status: PlatformImageBuildStatus
    error_code: str
    scan_status: PlatformImageBuildScanStatus
    verification_status: PlatformImageBuildVerificationStatus
    added_bytes: int
    build_seconds: int
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    builder_target_id: Union[Unset, str] = UNSET
    builder_target_name: Union[Unset, str] = UNSET
    builder_node_id: Union[Unset, str] = UNSET
    started_at: Union[Unset, datetime.datetime] = UNSET
    finished_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        tenant_id = self.tenant_id

        tenant_slug = self.tenant_slug

        tenant_name = self.tenant_name

        custom_image_id = self.custom_image_id

        custom_image_key = self.custom_image_key

        custom_image_name = self.custom_image_name

        revision = self.revision

        runtime_version_id = self.runtime_version_id

        runtime_version = self.runtime_version

        platform = self.platform.value

        trigger = self.trigger.value

        status = self.status.value

        error_code = self.error_code

        scan_status = self.scan_status.value

        verification_status = self.verification_status.value

        added_bytes = self.added_bytes

        build_seconds = self.build_seconds

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id

        builder_target_id = self.builder_target_id

        builder_target_name = self.builder_target_name

        builder_node_id = self.builder_node_id

        started_at: Union[Unset, str] = UNSET
        if not isinstance(self.started_at, Unset):
            started_at = self.started_at.isoformat()

        finished_at: Union[Unset, str] = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "tenant_id": tenant_id,
            "tenant_slug": tenant_slug,
            "tenant_name": tenant_name,
            "custom_image_id": custom_image_id,
            "custom_image_key": custom_image_key,
            "custom_image_name": custom_image_name,
            "revision": revision,
            "runtime_version_id": runtime_version_id,
            "runtime_version": runtime_version,
            "platform": platform,
            "trigger": trigger,
            "status": status,
            "error_code": error_code,
            "scan_status": scan_status,
            "verification_status": verification_status,
            "added_bytes": added_bytes,
            "build_seconds": build_seconds,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if builder_target_id is not UNSET:
            field_dict["builder_target_id"] = builder_target_id
        if builder_target_name is not UNSET:
            field_dict["builder_target_name"] = builder_target_name
        if builder_node_id is not UNSET:
            field_dict["builder_node_id"] = builder_node_id
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        tenant_id = d.pop("tenant_id")

        tenant_slug = d.pop("tenant_slug")

        tenant_name = d.pop("tenant_name")

        custom_image_id = d.pop("custom_image_id")

        custom_image_key = d.pop("custom_image_key")

        custom_image_name = d.pop("custom_image_name")

        revision = d.pop("revision")

        runtime_version_id = d.pop("runtime_version_id")

        runtime_version = d.pop("runtime_version")

        platform = PlatformImageBuildPlatform(d.pop("platform"))




        trigger = PlatformImageBuildTrigger(d.pop("trigger"))




        status = PlatformImageBuildStatus(d.pop("status"))




        error_code = d.pop("error_code")

        scan_status = PlatformImageBuildScanStatus(d.pop("scan_status"))




        verification_status = PlatformImageBuildVerificationStatus(d.pop("verification_status"))




        added_bytes = d.pop("added_bytes")

        build_seconds = d.pop("build_seconds")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        builder_target_id = d.pop("builder_target_id", UNSET)

        builder_target_name = d.pop("builder_target_name", UNSET)

        builder_node_id = d.pop("builder_node_id", UNSET)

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




        platform_image_build = cls(
            id=id,
            tenant_id=tenant_id,
            tenant_slug=tenant_slug,
            tenant_name=tenant_name,
            custom_image_id=custom_image_id,
            custom_image_key=custom_image_key,
            custom_image_name=custom_image_name,
            revision=revision,
            runtime_version_id=runtime_version_id,
            runtime_version=runtime_version,
            platform=platform,
            trigger=trigger,
            status=status,
            error_code=error_code,
            scan_status=scan_status,
            verification_status=verification_status,
            added_bytes=added_bytes,
            build_seconds=build_seconds,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
            builder_target_id=builder_target_id,
            builder_target_name=builder_target_name,
            builder_node_id=builder_node_id,
            started_at=started_at,
            finished_at=finished_at,
        )


        platform_image_build.additional_properties = d
        return platform_image_build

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
