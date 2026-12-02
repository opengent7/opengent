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

from ..models.operation_actor_type import OperationActorType
from ..models.operation_status import OperationStatus
from ..models.operation_type import OperationType
from ..models.operation_waiting_reason import OperationWaitingReason
from ..types import UNSET, Unset

T = TypeVar("T", bound="Operation")



@_attrs_define
class Operation:
    """ 
        Attributes:
            id (str):
            instance_id (str):
            type_ (OperationType):
            status (OperationStatus):
            error_code (str): 失败原因码，例如 `NO_CAPACITY`、`CANCELLED`（用户取消了等待容量的操作）
            error_message (str):
            created_at (datetime.datetime):
            project_id (Union[Unset, str]):
            instance_name (Union[Unset, str]): 实例名称（`listOperations` 列表返回）
            snapshot_id (Union[Unset, str]): 本次操作创建的快照（`snapshot` 的手动快照、`rebuild` 的重建前快照）
            restore_snapshot_id (Union[Unset, str]): 重建时恢复的快照（`rebuild`）
            actor_type (Union[Unset, OperationActorType]): 发起方：用户（含服务账号）或系统（空闲休眠、回收、恢复等）
            requested_by (Union[Unset, str]): 发起操作的用户（`actor_type=user` 且用户仍存在时）
            waiting_reason (Union[Unset, OperationWaitingReason]): 操作正在等待容量时的原因（D-115），不等待时省略：`NO_CAPACITY`
                没有放得下实例的节点（创建、重试放置，或启动、唤醒时原节点剩余
                容量不足）；`UNSCHEDULABLE` K8s / K3s 集群中实例的 Pod 正在等待调度。等待超过 `lifecycle.schedule_timeout`（默认 10 分钟）后
                操作以 `NO_CAPACITY` 失败。
            waiting_message (Union[Unset, str]): 等待原因的说明（例如调度器给出的原因），只用于展示
            waiting_since (Union[Unset, datetime.datetime]): 开始等待的时间
            cancel_requested_at (Union[Unset, datetime.datetime]): 用户请求取消的时间（`cancelOperation`）；取消异步完成
            cancellable (Union[Unset, bool]): 现在能否取消（正在等待容量的创建、重试、启动、唤醒，且尚未请求取消）；不能取消时省略或为 false
            started_at (Union[Unset, datetime.datetime]):
            finished_at (Union[Unset, datetime.datetime]):
     """

    id: str
    instance_id: str
    type_: OperationType
    status: OperationStatus
    error_code: str
    error_message: str
    created_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    instance_name: Union[Unset, str] = UNSET
    snapshot_id: Union[Unset, str] = UNSET
    restore_snapshot_id: Union[Unset, str] = UNSET
    actor_type: Union[Unset, OperationActorType] = UNSET
    requested_by: Union[Unset, str] = UNSET
    waiting_reason: Union[Unset, OperationWaitingReason] = UNSET
    waiting_message: Union[Unset, str] = UNSET
    waiting_since: Union[Unset, datetime.datetime] = UNSET
    cancel_requested_at: Union[Unset, datetime.datetime] = UNSET
    cancellable: Union[Unset, bool] = UNSET
    started_at: Union[Unset, datetime.datetime] = UNSET
    finished_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        instance_id = self.instance_id

        type_ = self.type_.value

        status = self.status.value

        error_code = self.error_code

        error_message = self.error_message

        created_at = self.created_at.isoformat()

        project_id = self.project_id

        instance_name = self.instance_name

        snapshot_id = self.snapshot_id

        restore_snapshot_id = self.restore_snapshot_id

        actor_type: Union[Unset, str] = UNSET
        if not isinstance(self.actor_type, Unset):
            actor_type = self.actor_type.value


        requested_by = self.requested_by

        waiting_reason: Union[Unset, str] = UNSET
        if not isinstance(self.waiting_reason, Unset):
            waiting_reason = self.waiting_reason.value


        waiting_message = self.waiting_message

        waiting_since: Union[Unset, str] = UNSET
        if not isinstance(self.waiting_since, Unset):
            waiting_since = self.waiting_since.isoformat()

        cancel_requested_at: Union[Unset, str] = UNSET
        if not isinstance(self.cancel_requested_at, Unset):
            cancel_requested_at = self.cancel_requested_at.isoformat()

        cancellable = self.cancellable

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
            "instance_id": instance_id,
            "type": type_,
            "status": status,
            "error_code": error_code,
            "error_message": error_message,
            "created_at": created_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if instance_name is not UNSET:
            field_dict["instance_name"] = instance_name
        if snapshot_id is not UNSET:
            field_dict["snapshot_id"] = snapshot_id
        if restore_snapshot_id is not UNSET:
            field_dict["restore_snapshot_id"] = restore_snapshot_id
        if actor_type is not UNSET:
            field_dict["actor_type"] = actor_type
        if requested_by is not UNSET:
            field_dict["requested_by"] = requested_by
        if waiting_reason is not UNSET:
            field_dict["waiting_reason"] = waiting_reason
        if waiting_message is not UNSET:
            field_dict["waiting_message"] = waiting_message
        if waiting_since is not UNSET:
            field_dict["waiting_since"] = waiting_since
        if cancel_requested_at is not UNSET:
            field_dict["cancel_requested_at"] = cancel_requested_at
        if cancellable is not UNSET:
            field_dict["cancellable"] = cancellable
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        instance_id = d.pop("instance_id")

        type_ = OperationType(d.pop("type"))




        status = OperationStatus(d.pop("status"))




        error_code = d.pop("error_code")

        error_message = d.pop("error_message")

        created_at = isoparse(d.pop("created_at"))




        project_id = d.pop("project_id", UNSET)

        instance_name = d.pop("instance_name", UNSET)

        snapshot_id = d.pop("snapshot_id", UNSET)

        restore_snapshot_id = d.pop("restore_snapshot_id", UNSET)

        _actor_type = d.pop("actor_type", UNSET)
        actor_type: Union[Unset, OperationActorType]
        if isinstance(_actor_type,  Unset):
            actor_type = UNSET
        else:
            actor_type = OperationActorType(_actor_type)




        requested_by = d.pop("requested_by", UNSET)

        _waiting_reason = d.pop("waiting_reason", UNSET)
        waiting_reason: Union[Unset, OperationWaitingReason]
        if isinstance(_waiting_reason,  Unset):
            waiting_reason = UNSET
        else:
            waiting_reason = OperationWaitingReason(_waiting_reason)




        waiting_message = d.pop("waiting_message", UNSET)

        _waiting_since = d.pop("waiting_since", UNSET)
        waiting_since: Union[Unset, datetime.datetime]
        if isinstance(_waiting_since,  Unset):
            waiting_since = UNSET
        else:
            waiting_since = isoparse(_waiting_since)




        _cancel_requested_at = d.pop("cancel_requested_at", UNSET)
        cancel_requested_at: Union[Unset, datetime.datetime]
        if isinstance(_cancel_requested_at,  Unset):
            cancel_requested_at = UNSET
        else:
            cancel_requested_at = isoparse(_cancel_requested_at)




        cancellable = d.pop("cancellable", UNSET)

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




        operation = cls(
            id=id,
            instance_id=instance_id,
            type_=type_,
            status=status,
            error_code=error_code,
            error_message=error_message,
            created_at=created_at,
            project_id=project_id,
            instance_name=instance_name,
            snapshot_id=snapshot_id,
            restore_snapshot_id=restore_snapshot_id,
            actor_type=actor_type,
            requested_by=requested_by,
            waiting_reason=waiting_reason,
            waiting_message=waiting_message,
            waiting_since=waiting_since,
            cancel_requested_at=cancel_requested_at,
            cancellable=cancellable,
            started_at=started_at,
            finished_at=finished_at,
        )


        operation.additional_properties = d
        return operation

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
