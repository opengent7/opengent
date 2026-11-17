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

from ..models.break_glass_grant_approval_mode import BreakGlassGrantApprovalMode
from ..models.break_glass_grant_kind import BreakGlassGrantKind
from ..models.break_glass_grant_status import BreakGlassGrantStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="BreakGlassGrant")



@_attrs_define
class BreakGlassGrant:
    """ 
        Example:
            {'id': 'bkg_01j9z3k6x8q2w5e7r9t1y3u5i7', 'kind': 'break_glass', 'instance_id': 'ins_01j9z3k6x8q2w5e7r9t1y3u5i7',
                'project_id': 'prj_01j9z3k6x8q2w5e7r9t1y3u5i7', 'owner_id': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'requester_id':
                'usr_01j9z4a1b2c3d4e5f6g7h8j9k0', 'reason': 'Investigate a failed start (ticket OPS-1024)', 'duration_minutes':
                60, 'include_filesystem': False, 'approval_mode': 'owner_approval', 'status': 'active', 'approval_deadline':
                '2026-10-25T08:30:00Z', 'activated_at': '2026-10-25T08:12:00Z', 'expires_at': '2026-10-25T09:12:00Z',
                'decided_at': '2026-10-25T08:12:00Z', 'decided_by': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'created_at':
                '2026-10-25T08:00:00Z'}

        Attributes:
            id (str):
            kind (BreakGlassGrantKind): `share` 时 `requester_id` 是被分享人，`reason` 是所有者的备注（可为空）
            instance_id (str):
            project_id (str):
            owner_id (str): 申请时的实例所有者
            requester_id (str):
            reason (str):
            duration_minutes (int):
            include_filesystem (bool):
            approval_mode (BreakGlassGrantApprovalMode): 申请时租户的审批方式
            status (BreakGlassGrantStatus):
            created_at (datetime.datetime):
            approval_deadline (Union[Unset, datetime.datetime]): 等待审批的截止时间（只在 pending 时有）
            activated_at (Union[Unset, datetime.datetime]):
            expires_at (Union[Unset, datetime.datetime]):
            decided_at (Union[Unset, datetime.datetime]):
            decided_by (Union[Unset, str]): 批准或拒绝的人；超时自动拒绝时为空
            revoked_at (Union[Unset, datetime.datetime]):
            revoked_by (Union[Unset, str]):
     """

    id: str
    kind: BreakGlassGrantKind
    instance_id: str
    project_id: str
    owner_id: str
    requester_id: str
    reason: str
    duration_minutes: int
    include_filesystem: bool
    approval_mode: BreakGlassGrantApprovalMode
    status: BreakGlassGrantStatus
    created_at: datetime.datetime
    approval_deadline: Union[Unset, datetime.datetime] = UNSET
    activated_at: Union[Unset, datetime.datetime] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    decided_at: Union[Unset, datetime.datetime] = UNSET
    decided_by: Union[Unset, str] = UNSET
    revoked_at: Union[Unset, datetime.datetime] = UNSET
    revoked_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        kind = self.kind.value

        instance_id = self.instance_id

        project_id = self.project_id

        owner_id = self.owner_id

        requester_id = self.requester_id

        reason = self.reason

        duration_minutes = self.duration_minutes

        include_filesystem = self.include_filesystem

        approval_mode = self.approval_mode.value

        status = self.status.value

        created_at = self.created_at.isoformat()

        approval_deadline: Union[Unset, str] = UNSET
        if not isinstance(self.approval_deadline, Unset):
            approval_deadline = self.approval_deadline.isoformat()

        activated_at: Union[Unset, str] = UNSET
        if not isinstance(self.activated_at, Unset):
            activated_at = self.activated_at.isoformat()

        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        decided_at: Union[Unset, str] = UNSET
        if not isinstance(self.decided_at, Unset):
            decided_at = self.decided_at.isoformat()

        decided_by = self.decided_by

        revoked_at: Union[Unset, str] = UNSET
        if not isinstance(self.revoked_at, Unset):
            revoked_at = self.revoked_at.isoformat()

        revoked_by = self.revoked_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "kind": kind,
            "instance_id": instance_id,
            "project_id": project_id,
            "owner_id": owner_id,
            "requester_id": requester_id,
            "reason": reason,
            "duration_minutes": duration_minutes,
            "include_filesystem": include_filesystem,
            "approval_mode": approval_mode,
            "status": status,
            "created_at": created_at,
        })
        if approval_deadline is not UNSET:
            field_dict["approval_deadline"] = approval_deadline
        if activated_at is not UNSET:
            field_dict["activated_at"] = activated_at
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if decided_at is not UNSET:
            field_dict["decided_at"] = decided_at
        if decided_by is not UNSET:
            field_dict["decided_by"] = decided_by
        if revoked_at is not UNSET:
            field_dict["revoked_at"] = revoked_at
        if revoked_by is not UNSET:
            field_dict["revoked_by"] = revoked_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        kind = BreakGlassGrantKind(d.pop("kind"))




        instance_id = d.pop("instance_id")

        project_id = d.pop("project_id")

        owner_id = d.pop("owner_id")

        requester_id = d.pop("requester_id")

        reason = d.pop("reason")

        duration_minutes = d.pop("duration_minutes")

        include_filesystem = d.pop("include_filesystem")

        approval_mode = BreakGlassGrantApprovalMode(d.pop("approval_mode"))




        status = BreakGlassGrantStatus(d.pop("status"))




        created_at = isoparse(d.pop("created_at"))




        _approval_deadline = d.pop("approval_deadline", UNSET)
        approval_deadline: Union[Unset, datetime.datetime]
        if isinstance(_approval_deadline,  Unset):
            approval_deadline = UNSET
        else:
            approval_deadline = isoparse(_approval_deadline)




        _activated_at = d.pop("activated_at", UNSET)
        activated_at: Union[Unset, datetime.datetime]
        if isinstance(_activated_at,  Unset):
            activated_at = UNSET
        else:
            activated_at = isoparse(_activated_at)




        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        _decided_at = d.pop("decided_at", UNSET)
        decided_at: Union[Unset, datetime.datetime]
        if isinstance(_decided_at,  Unset):
            decided_at = UNSET
        else:
            decided_at = isoparse(_decided_at)




        decided_by = d.pop("decided_by", UNSET)

        _revoked_at = d.pop("revoked_at", UNSET)
        revoked_at: Union[Unset, datetime.datetime]
        if isinstance(_revoked_at,  Unset):
            revoked_at = UNSET
        else:
            revoked_at = isoparse(_revoked_at)




        revoked_by = d.pop("revoked_by", UNSET)

        break_glass_grant = cls(
            id=id,
            kind=kind,
            instance_id=instance_id,
            project_id=project_id,
            owner_id=owner_id,
            requester_id=requester_id,
            reason=reason,
            duration_minutes=duration_minutes,
            include_filesystem=include_filesystem,
            approval_mode=approval_mode,
            status=status,
            created_at=created_at,
            approval_deadline=approval_deadline,
            activated_at=activated_at,
            expires_at=expires_at,
            decided_at=decided_at,
            decided_by=decided_by,
            revoked_at=revoked_at,
            revoked_by=revoked_by,
        )


        break_glass_grant.additional_properties = d
        return break_glass_grant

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
