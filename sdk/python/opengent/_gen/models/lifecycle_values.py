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

from ..types import UNSET, Unset

T = TypeVar("T", bound="LifecycleValues")



@_attrs_define
class LifecycleValues:
    """ 
        Attributes:
            idle_timeout_minutes (int):
            member_adjustable (bool):
            keep_awake_max_hours (int):
            pending_approval_hold_minutes (int):
            hibernate_grace_seconds (int):
            member_pin_allowed (bool):
            deletion_grace_hours (int):
            reclaim_after_days (int):
            reclaim_notice_days (list[int]):
            snapshot_on_reclaim (bool):
            archive_retention_days (int):
            snapshot_interval_hours (int):
            snapshot_retain (int):
     """

    idle_timeout_minutes: int
    member_adjustable: bool
    keep_awake_max_hours: int
    pending_approval_hold_minutes: int
    hibernate_grace_seconds: int
    member_pin_allowed: bool
    deletion_grace_hours: int
    reclaim_after_days: int
    reclaim_notice_days: list[int]
    snapshot_on_reclaim: bool
    archive_retention_days: int
    snapshot_interval_hours: int
    snapshot_retain: int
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

        reclaim_notice_days = self.reclaim_notice_days



        snapshot_on_reclaim = self.snapshot_on_reclaim

        archive_retention_days = self.archive_retention_days

        snapshot_interval_hours = self.snapshot_interval_hours

        snapshot_retain = self.snapshot_retain


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "idle_timeout_minutes": idle_timeout_minutes,
            "member_adjustable": member_adjustable,
            "keep_awake_max_hours": keep_awake_max_hours,
            "pending_approval_hold_minutes": pending_approval_hold_minutes,
            "hibernate_grace_seconds": hibernate_grace_seconds,
            "member_pin_allowed": member_pin_allowed,
            "deletion_grace_hours": deletion_grace_hours,
            "reclaim_after_days": reclaim_after_days,
            "reclaim_notice_days": reclaim_notice_days,
            "snapshot_on_reclaim": snapshot_on_reclaim,
            "archive_retention_days": archive_retention_days,
            "snapshot_interval_hours": snapshot_interval_hours,
            "snapshot_retain": snapshot_retain,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        idle_timeout_minutes = d.pop("idle_timeout_minutes")

        member_adjustable = d.pop("member_adjustable")

        keep_awake_max_hours = d.pop("keep_awake_max_hours")

        pending_approval_hold_minutes = d.pop("pending_approval_hold_minutes")

        hibernate_grace_seconds = d.pop("hibernate_grace_seconds")

        member_pin_allowed = d.pop("member_pin_allowed")

        deletion_grace_hours = d.pop("deletion_grace_hours")

        reclaim_after_days = d.pop("reclaim_after_days")

        reclaim_notice_days = cast(list[int], d.pop("reclaim_notice_days"))


        snapshot_on_reclaim = d.pop("snapshot_on_reclaim")

        archive_retention_days = d.pop("archive_retention_days")

        snapshot_interval_hours = d.pop("snapshot_interval_hours")

        snapshot_retain = d.pop("snapshot_retain")

        lifecycle_values = cls(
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


        lifecycle_values.additional_properties = d
        return lifecycle_values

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
