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
            error_code (str):
            error_message (str):
            created_at (datetime.datetime):
            snapshot_id (Union[Unset, str]): 本次操作创建的快照（`snapshot` 的手动快照、`rebuild` 的重建前快照）
            restore_snapshot_id (Union[Unset, str]): 重建时恢复的快照（`rebuild`）
            actor_type (Union[Unset, OperationActorType]): 发起方：用户（含服务账号）或系统（空闲休眠、回收、恢复等）
            requested_by (Union[Unset, str]): 发起操作的用户（`actor_type=user` 且用户仍存在时）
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
    snapshot_id: Union[Unset, str] = UNSET
    restore_snapshot_id: Union[Unset, str] = UNSET
    actor_type: Union[Unset, OperationActorType] = UNSET
    requested_by: Union[Unset, str] = UNSET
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

        snapshot_id = self.snapshot_id

        restore_snapshot_id = self.restore_snapshot_id

        actor_type: Union[Unset, str] = UNSET
        if not isinstance(self.actor_type, Unset):
            actor_type = self.actor_type.value


        requested_by = self.requested_by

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
        if snapshot_id is not UNSET:
            field_dict["snapshot_id"] = snapshot_id
        if restore_snapshot_id is not UNSET:
            field_dict["restore_snapshot_id"] = restore_snapshot_id
        if actor_type is not UNSET:
            field_dict["actor_type"] = actor_type
        if requested_by is not UNSET:
            field_dict["requested_by"] = requested_by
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




        snapshot_id = d.pop("snapshot_id", UNSET)

        restore_snapshot_id = d.pop("restore_snapshot_id", UNSET)

        _actor_type = d.pop("actor_type", UNSET)
        actor_type: Union[Unset, OperationActorType]
        if isinstance(_actor_type,  Unset):
            actor_type = UNSET
        else:
            actor_type = OperationActorType(_actor_type)




        requested_by = d.pop("requested_by", UNSET)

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
            snapshot_id=snapshot_id,
            restore_snapshot_id=restore_snapshot_id,
            actor_type=actor_type,
            requested_by=requested_by,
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
