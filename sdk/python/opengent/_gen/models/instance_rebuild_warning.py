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

from ..models.instance_rebuild_warning_code import InstanceRebuildWarningCode
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceRebuildWarning")



@_attrs_define
class InstanceRebuildWarning:
    """ 最近一次重建数据保护的结果（D-079，t3code#57；与 `image_warning`、`egress_warning` 相同，除了经事件流 `instance.warning`
    推送也保存在实例上，离线的客户端也能看到）。重建被拒绝、没有删除任何数据时写入（操作与实例原因为 `DATA_NOT_PROTECTED` 或
    `SNAPSHOT_FALLBACK_NOT_CONFIRMED`）：`reason=confirmation_required` 表示可以从 `snapshot_id`（完成于 `snapshot_completed_at`）
    恢复到新的一组卷，客户端据此提示"从某时刻的快照恢复"，确认后再次 `:rebuild` 并带 `confirm_snapshot_fallback=true`
    （快照之后的写入留在原卷中）；`no_snapshot`（没有可恢复的快照）与 `volumes_not_retained`（目标删除沙箱时无法保留原卷）需要
    管理员人工导出或修复。发起新的重建（任何入口）或重建成功时清除；没有时省略。实例可见的角色（含所有者）都能读取。

        Attributes:
            code (InstanceRebuildWarningCode):
            reason (str): `no_snapshot` / `confirmation_required` / `volumes_not_retained`（之后可能增加取值） Example:
                confirmation_required.
            occurred_at (datetime.datetime):
            snapshot_id (Union[Unset, str]): 可以恢复的快照（`reason=confirmation_required` 时给出） Example:
                snp_01j9z3k6x8q2w5e7r9t1y3u5i7.
            snapshot_completed_at (Union[Unset, datetime.datetime]): 该快照完成的时间（恢复到的时间点）
            operation_id (Union[Unset, str]): 被拒绝的重建操作
     """

    code: InstanceRebuildWarningCode
    reason: str
    occurred_at: datetime.datetime
    snapshot_id: Union[Unset, str] = UNSET
    snapshot_completed_at: Union[Unset, datetime.datetime] = UNSET
    operation_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code.value

        reason = self.reason

        occurred_at = self.occurred_at.isoformat()

        snapshot_id = self.snapshot_id

        snapshot_completed_at: Union[Unset, str] = UNSET
        if not isinstance(self.snapshot_completed_at, Unset):
            snapshot_completed_at = self.snapshot_completed_at.isoformat()

        operation_id = self.operation_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "reason": reason,
            "occurred_at": occurred_at,
        })
        if snapshot_id is not UNSET:
            field_dict["snapshot_id"] = snapshot_id
        if snapshot_completed_at is not UNSET:
            field_dict["snapshot_completed_at"] = snapshot_completed_at
        if operation_id is not UNSET:
            field_dict["operation_id"] = operation_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = InstanceRebuildWarningCode(d.pop("code"))




        reason = d.pop("reason")

        occurred_at = isoparse(d.pop("occurred_at"))




        snapshot_id = d.pop("snapshot_id", UNSET)

        _snapshot_completed_at = d.pop("snapshot_completed_at", UNSET)
        snapshot_completed_at: Union[Unset, datetime.datetime]
        if isinstance(_snapshot_completed_at,  Unset):
            snapshot_completed_at = UNSET
        else:
            snapshot_completed_at = isoparse(_snapshot_completed_at)




        operation_id = d.pop("operation_id", UNSET)

        instance_rebuild_warning = cls(
            code=code,
            reason=reason,
            occurred_at=occurred_at,
            snapshot_id=snapshot_id,
            snapshot_completed_at=snapshot_completed_at,
            operation_id=operation_id,
        )


        instance_rebuild_warning.additional_properties = d
        return instance_rebuild_warning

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
