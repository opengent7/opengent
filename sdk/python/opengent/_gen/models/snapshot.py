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

from ..models.snapshot_format_version import SnapshotFormatVersion
from ..models.snapshot_status import SnapshotStatus
from ..models.snapshot_type import SnapshotType
from ..types import UNSET, Unset

T = TypeVar("T", bound="Snapshot")



@_attrs_define
class Snapshot:
    """ 实例快照（PRD §5.3.7）。快照内容是实例持久卷（/home/agent 与 /workspace）在实例侧加密后的密文。

        Attributes:
            id (str):
            instance_id (str):
            project_id (str):
            owner_id (str): 实例所有者；快照计入其成员存储配额
            type_ (SnapshotType):
            status (SnapshotStatus): `available` 才能用于恢复；`failed` 只能删除
            size_bytes (int): 格式 1 为密文大小；格式 2 为本次新增的字节（新的 pack 与索引，未改动的内容不重复存储）。完成前为 0
            format_version (SnapshotFormatVersion): 快照格式（D-058）：1 为整体打包；2 为按内容切块、同一实例的快照之间去重
            referenced_bytes (int): 格式 2 的快照引用的全部数据（含与其他快照共享的部分）的大小；格式 1 为 0
            created_at (datetime.datetime):
            runtime_version_id (Union[None, Unset, str]):
            operation_id (Union[None, Unset, str]): 创建快照的实例操作
            error (Union[Unset, str]): 失败原因（`failed` 时）
            created_by (Union[None, Unset, str]):
            completed_at (Union[None, Unset, datetime.datetime]):
            expires_at (Union[None, Unset, datetime.datetime]): 定时与回收快照的保留期限；为空表示一直保留到删除
     """

    id: str
    instance_id: str
    project_id: str
    owner_id: str
    type_: SnapshotType
    status: SnapshotStatus
    size_bytes: int
    format_version: SnapshotFormatVersion
    referenced_bytes: int
    created_at: datetime.datetime
    runtime_version_id: Union[None, Unset, str] = UNSET
    operation_id: Union[None, Unset, str] = UNSET
    error: Union[Unset, str] = UNSET
    created_by: Union[None, Unset, str] = UNSET
    completed_at: Union[None, Unset, datetime.datetime] = UNSET
    expires_at: Union[None, Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        instance_id = self.instance_id

        project_id = self.project_id

        owner_id = self.owner_id

        type_ = self.type_.value

        status = self.status.value

        size_bytes = self.size_bytes

        format_version = self.format_version.value

        referenced_bytes = self.referenced_bytes

        created_at = self.created_at.isoformat()

        runtime_version_id: Union[None, Unset, str]
        if isinstance(self.runtime_version_id, Unset):
            runtime_version_id = UNSET
        else:
            runtime_version_id = self.runtime_version_id

        operation_id: Union[None, Unset, str]
        if isinstance(self.operation_id, Unset):
            operation_id = UNSET
        else:
            operation_id = self.operation_id

        error = self.error

        created_by: Union[None, Unset, str]
        if isinstance(self.created_by, Unset):
            created_by = UNSET
        else:
            created_by = self.created_by

        completed_at: Union[None, Unset, str]
        if isinstance(self.completed_at, Unset):
            completed_at = UNSET
        elif isinstance(self.completed_at, datetime.datetime):
            completed_at = self.completed_at.isoformat()
        else:
            completed_at = self.completed_at

        expires_at: Union[None, Unset, str]
        if isinstance(self.expires_at, Unset):
            expires_at = UNSET
        elif isinstance(self.expires_at, datetime.datetime):
            expires_at = self.expires_at.isoformat()
        else:
            expires_at = self.expires_at


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "instance_id": instance_id,
            "project_id": project_id,
            "owner_id": owner_id,
            "type": type_,
            "status": status,
            "size_bytes": size_bytes,
            "format_version": format_version,
            "referenced_bytes": referenced_bytes,
            "created_at": created_at,
        })
        if runtime_version_id is not UNSET:
            field_dict["runtime_version_id"] = runtime_version_id
        if operation_id is not UNSET:
            field_dict["operation_id"] = operation_id
        if error is not UNSET:
            field_dict["error"] = error
        if created_by is not UNSET:
            field_dict["created_by"] = created_by
        if completed_at is not UNSET:
            field_dict["completed_at"] = completed_at
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        instance_id = d.pop("instance_id")

        project_id = d.pop("project_id")

        owner_id = d.pop("owner_id")

        type_ = SnapshotType(d.pop("type"))




        status = SnapshotStatus(d.pop("status"))




        size_bytes = d.pop("size_bytes")

        format_version = SnapshotFormatVersion(d.pop("format_version"))




        referenced_bytes = d.pop("referenced_bytes")

        created_at = isoparse(d.pop("created_at"))




        def _parse_runtime_version_id(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        runtime_version_id = _parse_runtime_version_id(d.pop("runtime_version_id", UNSET))


        def _parse_operation_id(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        operation_id = _parse_operation_id(d.pop("operation_id", UNSET))


        error = d.pop("error", UNSET)

        def _parse_created_by(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        created_by = _parse_created_by(d.pop("created_by", UNSET))


        def _parse_completed_at(data: object) -> Union[None, Unset, datetime.datetime]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                completed_at_type_0 = isoparse(data)



                return completed_at_type_0
            except: # noqa: E722
                pass
            return cast(Union[None, Unset, datetime.datetime], data)

        completed_at = _parse_completed_at(d.pop("completed_at", UNSET))


        def _parse_expires_at(data: object) -> Union[None, Unset, datetime.datetime]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                expires_at_type_0 = isoparse(data)



                return expires_at_type_0
            except: # noqa: E722
                pass
            return cast(Union[None, Unset, datetime.datetime], data)

        expires_at = _parse_expires_at(d.pop("expires_at", UNSET))


        snapshot = cls(
            id=id,
            instance_id=instance_id,
            project_id=project_id,
            owner_id=owner_id,
            type_=type_,
            status=status,
            size_bytes=size_bytes,
            format_version=format_version,
            referenced_bytes=referenced_bytes,
            created_at=created_at,
            runtime_version_id=runtime_version_id,
            operation_id=operation_id,
            error=error,
            created_by=created_by,
            completed_at=completed_at,
            expires_at=expires_at,
        )


        snapshot.additional_properties = d
        return snapshot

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
