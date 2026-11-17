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

from ..models.service_account_role import ServiceAccountRole
from ..models.service_account_scopes_item import ServiceAccountScopesItem
from ..models.service_account_status import ServiceAccountStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="ServiceAccount")



@_attrs_define
class ServiceAccount:
    """ 
        Example:
            {'id': 'sa_01j9z3k6x8q2w5e7r9t1y3u5i7', 'name': 'ci-deployer', 'description': 'Creates preview instances from
                CI', 'role': 'project_member', 'project_ids': ['prj_01j9z3k6x8q2w5e7r9t1y3u5i7'], 'scopes': ['read', 'write'],
                'status': 'active', 'key_count': 1, 'last_used_at': '2026-10-25T07:45:00Z', 'created_by':
                'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'created_at': '2026-10-20T08:00:00Z', 'updated_at': '2026-10-20T08:00:00Z'}

        Attributes:
            id (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
            name (str):
            description (str):
            role (ServiceAccountRole):
            project_ids (list[str]): 项目范围（项目角色时）；`tenant_admin` 时为空
            scopes (list[ServiceAccountScopesItem]):
            status (ServiceAccountStatus):
            key_count (int): 有效 Key 数量
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            last_used_at (Union[Unset, datetime.datetime]): 任一 Key 最近一次使用的时间（按分钟粒度更新）
            created_by (Union[Unset, str]):
     """

    id: str
    name: str
    description: str
    role: ServiceAccountRole
    project_ids: list[str]
    scopes: list[ServiceAccountScopesItem]
    status: ServiceAccountStatus
    key_count: int
    created_at: datetime.datetime
    updated_at: datetime.datetime
    last_used_at: Union[Unset, datetime.datetime] = UNSET
    created_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        description = self.description

        role = self.role.value

        project_ids = self.project_ids



        scopes = []
        for scopes_item_data in self.scopes:
            scopes_item = scopes_item_data.value
            scopes.append(scopes_item)



        status = self.status.value

        key_count = self.key_count

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        last_used_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()

        created_by = self.created_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "description": description,
            "role": role,
            "project_ids": project_ids,
            "scopes": scopes,
            "status": status,
            "key_count": key_count,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at
        if created_by is not UNSET:
            field_dict["created_by"] = created_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        description = d.pop("description")

        role = ServiceAccountRole(d.pop("role"))




        project_ids = cast(list[str], d.pop("project_ids"))


        scopes = []
        _scopes = d.pop("scopes")
        for scopes_item_data in (_scopes):
            scopes_item = ServiceAccountScopesItem(scopes_item_data)



            scopes.append(scopes_item)


        status = ServiceAccountStatus(d.pop("status"))




        key_count = d.pop("key_count")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: Union[Unset, datetime.datetime]
        if isinstance(_last_used_at,  Unset):
            last_used_at = UNSET
        else:
            last_used_at = isoparse(_last_used_at)




        created_by = d.pop("created_by", UNSET)

        service_account = cls(
            id=id,
            name=name,
            description=description,
            role=role,
            project_ids=project_ids,
            scopes=scopes,
            status=status,
            key_count=key_count,
            created_at=created_at,
            updated_at=updated_at,
            last_used_at=last_used_at,
            created_by=created_by,
        )


        service_account.additional_properties = d
        return service_account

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
