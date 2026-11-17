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

from ..models.relay_cert_renewal_status import RelayCertRenewalStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="RelayCertRenewal")



@_attrs_define
class RelayCertRenewal:
    """ 
        Example:
            {'id': 'rcr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'relay_name': 'hk-1', 'spki_sha256':
                '5c0e9b2f1a7d4e6c8b3a9f0d2e4c6a8b1d3f5e7a9c0b2d4f6e8a1c3e5b7d9f0a', 'status': 'issued', 'current_not_after':
                '2026-11-01T00:00:00Z', 'request_count': 1, 'last_requested_at': '2026-10-25T08:00:00Z', 'requested_by':
                'gateway:opengent-gateway-0', 'decided_by': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'decided_at':
                '2026-10-25T08:10:00Z', 'issued_serial': '7f3a91c24e', 'issued_not_after': '2027-01-23T08:10:00Z', 'created_at':
                '2026-10-25T08:00:00Z', 'updated_at': '2026-10-25T08:10:00Z'}

        Attributes:
            id (str):
            relay_name (str):
            spki_sha256 (str): 中继私钥的 SPKI 指纹（与 Gateway 配置固定的指纹相同）
            status (RelayCertRenewalStatus):
            request_count (int):
            last_requested_at (datetime.datetime):
            requested_by (str): 收到请求的 Gateway 副本（`gateway:<副本>`）
            issued_serial (str): 签发的证书序列号（`issued` 时）
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            current_not_after (Union[Unset, datetime.datetime]): 请求续期时中继当前证书的到期时间；未知时省略
            decided_by (Union[Unset, str]): 批准或驳回的超级管理员
            decided_at (Union[Unset, datetime.datetime]):
            issued_not_after (Union[Unset, datetime.datetime]):
     """

    id: str
    relay_name: str
    spki_sha256: str
    status: RelayCertRenewalStatus
    request_count: int
    last_requested_at: datetime.datetime
    requested_by: str
    issued_serial: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    current_not_after: Union[Unset, datetime.datetime] = UNSET
    decided_by: Union[Unset, str] = UNSET
    decided_at: Union[Unset, datetime.datetime] = UNSET
    issued_not_after: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        relay_name = self.relay_name

        spki_sha256 = self.spki_sha256

        status = self.status.value

        request_count = self.request_count

        last_requested_at = self.last_requested_at.isoformat()

        requested_by = self.requested_by

        issued_serial = self.issued_serial

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        current_not_after: Union[Unset, str] = UNSET
        if not isinstance(self.current_not_after, Unset):
            current_not_after = self.current_not_after.isoformat()

        decided_by = self.decided_by

        decided_at: Union[Unset, str] = UNSET
        if not isinstance(self.decided_at, Unset):
            decided_at = self.decided_at.isoformat()

        issued_not_after: Union[Unset, str] = UNSET
        if not isinstance(self.issued_not_after, Unset):
            issued_not_after = self.issued_not_after.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "relay_name": relay_name,
            "spki_sha256": spki_sha256,
            "status": status,
            "request_count": request_count,
            "last_requested_at": last_requested_at,
            "requested_by": requested_by,
            "issued_serial": issued_serial,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if current_not_after is not UNSET:
            field_dict["current_not_after"] = current_not_after
        if decided_by is not UNSET:
            field_dict["decided_by"] = decided_by
        if decided_at is not UNSET:
            field_dict["decided_at"] = decided_at
        if issued_not_after is not UNSET:
            field_dict["issued_not_after"] = issued_not_after

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        relay_name = d.pop("relay_name")

        spki_sha256 = d.pop("spki_sha256")

        status = RelayCertRenewalStatus(d.pop("status"))




        request_count = d.pop("request_count")

        last_requested_at = isoparse(d.pop("last_requested_at"))




        requested_by = d.pop("requested_by")

        issued_serial = d.pop("issued_serial")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _current_not_after = d.pop("current_not_after", UNSET)
        current_not_after: Union[Unset, datetime.datetime]
        if isinstance(_current_not_after,  Unset):
            current_not_after = UNSET
        else:
            current_not_after = isoparse(_current_not_after)




        decided_by = d.pop("decided_by", UNSET)

        _decided_at = d.pop("decided_at", UNSET)
        decided_at: Union[Unset, datetime.datetime]
        if isinstance(_decided_at,  Unset):
            decided_at = UNSET
        else:
            decided_at = isoparse(_decided_at)




        _issued_not_after = d.pop("issued_not_after", UNSET)
        issued_not_after: Union[Unset, datetime.datetime]
        if isinstance(_issued_not_after,  Unset):
            issued_not_after = UNSET
        else:
            issued_not_after = isoparse(_issued_not_after)




        relay_cert_renewal = cls(
            id=id,
            relay_name=relay_name,
            spki_sha256=spki_sha256,
            status=status,
            request_count=request_count,
            last_requested_at=last_requested_at,
            requested_by=requested_by,
            issued_serial=issued_serial,
            created_at=created_at,
            updated_at=updated_at,
            current_not_after=current_not_after,
            decided_by=decided_by,
            decided_at=decided_at,
            issued_not_after=issued_not_after,
        )


        relay_cert_renewal.additional_properties = d
        return relay_cert_renewal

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
