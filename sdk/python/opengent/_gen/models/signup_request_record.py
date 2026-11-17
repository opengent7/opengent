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

from ..models.signup_request_record_status import SignupRequestRecordStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="SignupRequestRecord")



@_attrs_define
class SignupRequestRecord:
    """ 
        Example:
            {'id': 'sgr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'email': 'owner@example.com', 'name': 'Dana Li', 'tenant_name':
                'Example Labs', 'tenant_slug': 'example-labs', 'status': 'approved', 'tenant_id':
                'tnt_01j9z5m2n3p4q5r6s7t8v9w0x1', 'verified_at': '2026-10-25T08:05:00Z', 'decided_at': '2026-10-25T09:00:00Z',
                'decided_by': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'created_at': '2026-10-25T08:00:00Z'}

        Attributes:
            id (str):
            email (str):
            name (str):
            tenant_name (str):
            tenant_slug (str):
            status (SignupRequestRecordStatus):
            created_at (datetime.datetime):
            reject_reason (Union[Unset, str]):
            tenant_id (Union[Unset, str]):
            verified_at (Union[Unset, datetime.datetime]):
            decided_at (Union[Unset, datetime.datetime]):
            decided_by (Union[Unset, str]):
     """

    id: str
    email: str
    name: str
    tenant_name: str
    tenant_slug: str
    status: SignupRequestRecordStatus
    created_at: datetime.datetime
    reject_reason: Union[Unset, str] = UNSET
    tenant_id: Union[Unset, str] = UNSET
    verified_at: Union[Unset, datetime.datetime] = UNSET
    decided_at: Union[Unset, datetime.datetime] = UNSET
    decided_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        email = self.email

        name = self.name

        tenant_name = self.tenant_name

        tenant_slug = self.tenant_slug

        status = self.status.value

        created_at = self.created_at.isoformat()

        reject_reason = self.reject_reason

        tenant_id = self.tenant_id

        verified_at: Union[Unset, str] = UNSET
        if not isinstance(self.verified_at, Unset):
            verified_at = self.verified_at.isoformat()

        decided_at: Union[Unset, str] = UNSET
        if not isinstance(self.decided_at, Unset):
            decided_at = self.decided_at.isoformat()

        decided_by = self.decided_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "email": email,
            "name": name,
            "tenant_name": tenant_name,
            "tenant_slug": tenant_slug,
            "status": status,
            "created_at": created_at,
        })
        if reject_reason is not UNSET:
            field_dict["reject_reason"] = reject_reason
        if tenant_id is not UNSET:
            field_dict["tenant_id"] = tenant_id
        if verified_at is not UNSET:
            field_dict["verified_at"] = verified_at
        if decided_at is not UNSET:
            field_dict["decided_at"] = decided_at
        if decided_by is not UNSET:
            field_dict["decided_by"] = decided_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        email = d.pop("email")

        name = d.pop("name")

        tenant_name = d.pop("tenant_name")

        tenant_slug = d.pop("tenant_slug")

        status = SignupRequestRecordStatus(d.pop("status"))




        created_at = isoparse(d.pop("created_at"))




        reject_reason = d.pop("reject_reason", UNSET)

        tenant_id = d.pop("tenant_id", UNSET)

        _verified_at = d.pop("verified_at", UNSET)
        verified_at: Union[Unset, datetime.datetime]
        if isinstance(_verified_at,  Unset):
            verified_at = UNSET
        else:
            verified_at = isoparse(_verified_at)




        _decided_at = d.pop("decided_at", UNSET)
        decided_at: Union[Unset, datetime.datetime]
        if isinstance(_decided_at,  Unset):
            decided_at = UNSET
        else:
            decided_at = isoparse(_decided_at)




        decided_by = d.pop("decided_by", UNSET)

        signup_request_record = cls(
            id=id,
            email=email,
            name=name,
            tenant_name=tenant_name,
            tenant_slug=tenant_slug,
            status=status,
            created_at=created_at,
            reject_reason=reject_reason,
            tenant_id=tenant_id,
            verified_at=verified_at,
            decided_at=decided_at,
            decided_by=decided_by,
        )


        signup_request_record.additional_properties = d
        return signup_request_record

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
