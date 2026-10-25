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

from ..types import UNSET, Unset

T = TypeVar("T", bound="LifecycleSettings")



@_attrs_define
class LifecycleSettings:
    """ 一层策略中设置的值；未出现的字段继承上一层

        Attributes:
            idle_timeout_minutes (Union[Unset, int]): 存活时间（分钟）；0 表示不自动休眠，否则 10 – 43200
            member_adjustable (Union[Unset, bool]):
            keep_awake_max_hours (Union[Unset, int]):
            pending_approval_hold_minutes (Union[Unset, int]): 待处理的权限确认阻止休眠的最长时间（分钟，最长 7 天）；0 表示不阻止
            hibernate_grace_seconds (Union[Unset, int]):
            member_pin_allowed (Union[Unset, bool]):
            deletion_grace_hours (Union[Unset, int]):
            reclaim_after_days (Union[Unset, int]): 休眠或停止的实例超过这么多天未使用后被回收（钉住的实例不回收）
            reclaim_notice_days (Union[Unset, list[int]]): 回收前提醒所有者的提前天数
            snapshot_on_reclaim (Union[Unset, bool]):
            archive_retention_days (Union[Unset, int]):
            snapshot_interval_hours (Union[Unset, int]): 定时快照的间隔小时数（需求文档 §5.3.7），0 表示关闭，否则 6–720；只能由租户管理员设置
            snapshot_retain (Union[Unset, int]): 每个实例保留的定时快照份数，超出时删除最旧的定时快照（手动等其他快照不受影响）
     """

    idle_timeout_minutes: Union[Unset, int] = UNSET
    member_adjustable: Union[Unset, bool] = UNSET
    keep_awake_max_hours: Union[Unset, int] = UNSET
    pending_approval_hold_minutes: Union[Unset, int] = UNSET
    hibernate_grace_seconds: Union[Unset, int] = UNSET
    member_pin_allowed: Union[Unset, bool] = UNSET
    deletion_grace_hours: Union[Unset, int] = UNSET
    reclaim_after_days: Union[Unset, int] = UNSET
    reclaim_notice_days: Union[Unset, list[int]] = UNSET
    snapshot_on_reclaim: Union[Unset, bool] = UNSET
    archive_retention_days: Union[Unset, int] = UNSET
    snapshot_interval_hours: Union[Unset, int] = UNSET
    snapshot_retain: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        idle_timeout_minutes = self.idle_timeout_minutes

        member_adjustable = self.member_adjustable

        keep_awake_max_hours = self.keep_awake_max_hours

        pending_approval_hold_minutes = self.pending_approval_hold_minutes

        hibernate_grace_seconds = self.hibernate_grace_seconds

        member_pin_allowed = self.member_pin_allowed

        deletion_grace_hours = self.deletion_grace_hours

        reclaim_after_days = self.reclaim_after_days

        reclaim_notice_days: Union[Unset, list[int]] = UNSET
        if not isinstance(self.reclaim_notice_days, Unset):
            reclaim_notice_days = self.reclaim_notice_days



        snapshot_on_reclaim = self.snapshot_on_reclaim

        archive_retention_days = self.archive_retention_days

        snapshot_interval_hours = self.snapshot_interval_hours

        snapshot_retain = self.snapshot_retain


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if idle_timeout_minutes is not UNSET:
            field_dict["idle_timeout_minutes"] = idle_timeout_minutes
        if member_adjustable is not UNSET:
            field_dict["member_adjustable"] = member_adjustable
        if keep_awake_max_hours is not UNSET:
            field_dict["keep_awake_max_hours"] = keep_awake_max_hours
        if pending_approval_hold_minutes is not UNSET:
            field_dict["pending_approval_hold_minutes"] = pending_approval_hold_minutes
        if hibernate_grace_seconds is not UNSET:
            field_dict["hibernate_grace_seconds"] = hibernate_grace_seconds
        if member_pin_allowed is not UNSET:
            field_dict["member_pin_allowed"] = member_pin_allowed
        if deletion_grace_hours is not UNSET:
            field_dict["deletion_grace_hours"] = deletion_grace_hours
        if reclaim_after_days is not UNSET:
            field_dict["reclaim_after_days"] = reclaim_after_days
        if reclaim_notice_days is not UNSET:
            field_dict["reclaim_notice_days"] = reclaim_notice_days
        if snapshot_on_reclaim is not UNSET:
            field_dict["snapshot_on_reclaim"] = snapshot_on_reclaim
        if archive_retention_days is not UNSET:
            field_dict["archive_retention_days"] = archive_retention_days
        if snapshot_interval_hours is not UNSET:
            field_dict["snapshot_interval_hours"] = snapshot_interval_hours
        if snapshot_retain is not UNSET:
            field_dict["snapshot_retain"] = snapshot_retain

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        idle_timeout_minutes = d.pop("idle_timeout_minutes", UNSET)

        member_adjustable = d.pop("member_adjustable", UNSET)

        keep_awake_max_hours = d.pop("keep_awake_max_hours", UNSET)

        pending_approval_hold_minutes = d.pop("pending_approval_hold_minutes", UNSET)

        hibernate_grace_seconds = d.pop("hibernate_grace_seconds", UNSET)

        member_pin_allowed = d.pop("member_pin_allowed", UNSET)

        deletion_grace_hours = d.pop("deletion_grace_hours", UNSET)

        reclaim_after_days = d.pop("reclaim_after_days", UNSET)

        reclaim_notice_days = cast(list[int], d.pop("reclaim_notice_days", UNSET))


        snapshot_on_reclaim = d.pop("snapshot_on_reclaim", UNSET)

        archive_retention_days = d.pop("archive_retention_days", UNSET)

        snapshot_interval_hours = d.pop("snapshot_interval_hours", UNSET)

        snapshot_retain = d.pop("snapshot_retain", UNSET)

        lifecycle_settings = cls(
            idle_timeout_minutes=idle_timeout_minutes,
            member_adjustable=member_adjustable,
            keep_awake_max_hours=keep_awake_max_hours,
            pending_approval_hold_minutes=pending_approval_hold_minutes,
            hibernate_grace_seconds=hibernate_grace_seconds,
            member_pin_allowed=member_pin_allowed,
            deletion_grace_hours=deletion_grace_hours,
            reclaim_after_days=reclaim_after_days,
            reclaim_notice_days=reclaim_notice_days,
            snapshot_on_reclaim=snapshot_on_reclaim,
            archive_retention_days=archive_retention_days,
            snapshot_interval_hours=snapshot_interval_hours,
            snapshot_retain=snapshot_retain,
        )


        lifecycle_settings.additional_properties = d
        return lifecycle_settings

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
