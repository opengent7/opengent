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

from ..models.tenant_domain_status import TenantDomainStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantDomain")



@_attrs_define
class TenantDomain:
    """ 
        Example:
            {'id': 'tdm_01j9example', 'tenant_id': 'tnt_01j9example', 'domain': 'acme.com', 'verification_token': 'random-
                token', 'status': 'verified', 'verified_at': '2026-10-19T00:00:00Z', 'auto_join': True, 'require_sso': True,
                'txt_record_name': '_opengent-verification.acme.com', 'txt_record_value': 'opengent-verification=random-token',
                'created_by': 'usr_01j9example', 'created_at': '2026-10-19T00:00:00Z', 'updated_at': '2026-10-19T00:00:00Z'}

        Attributes:
            id (str):
            tenant_id (str):
            domain (str):
            verification_token (str): DNS TXT 所需的随机所有权证明，非登录凭据。
            status (TenantDomainStatus):
            auto_join (bool):
            require_sso (bool):
            txt_record_name (str):
            txt_record_value (str):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            verified_at (Union[Unset, datetime.datetime]):
     """

    id: str
    tenant_id: str
    domain: str
    verification_token: str
    status: TenantDomainStatus
    auto_join: bool
    require_sso: bool
    txt_record_name: str
    txt_record_value: str
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    verified_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        tenant_id = self.tenant_id

        domain = self.domain

        verification_token = self.verification_token

        status = self.status.value

        auto_join = self.auto_join

        require_sso = self.require_sso

        txt_record_name = self.txt_record_name

        txt_record_value = self.txt_record_value

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        verified_at: Union[Unset, str] = UNSET
        if not isinstance(self.verified_at, Unset):
            verified_at = self.verified_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "tenant_id": tenant_id,
            "domain": domain,
            "verification_token": verification_token,
            "status": status,
            "auto_join": auto_join,
            "require_sso": require_sso,
            "txt_record_name": txt_record_name,
            "txt_record_value": txt_record_value,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if verified_at is not UNSET:
            field_dict["verified_at"] = verified_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        tenant_id = d.pop("tenant_id")

        domain = d.pop("domain")

        verification_token = d.pop("verification_token")

        status = TenantDomainStatus(d.pop("status"))




        auto_join = d.pop("auto_join")

        require_sso = d.pop("require_sso")

        txt_record_name = d.pop("txt_record_name")

        txt_record_value = d.pop("txt_record_value")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _verified_at = d.pop("verified_at", UNSET)
        verified_at: Union[Unset, datetime.datetime]
        if isinstance(_verified_at,  Unset):
            verified_at = UNSET
        else:
            verified_at = isoparse(_verified_at)




        tenant_domain = cls(
            id=id,
            tenant_id=tenant_id,
            domain=domain,
            verification_token=verification_token,
            status=status,
            auto_join=auto_join,
            require_sso=require_sso,
            txt_record_name=txt_record_name,
            txt_record_value=txt_record_value,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            verified_at=verified_at,
        )


        tenant_domain.additional_properties = d
        return tenant_domain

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
