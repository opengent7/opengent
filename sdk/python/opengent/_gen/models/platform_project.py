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
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.platform_project_status import PlatformProjectStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformProject")



@_attrs_define
class PlatformProject:
    """ 
        Attributes:
            id (str):
            tenant_id (str):
            tenant_slug (str):
            tenant_name (str):
            slug (str):
            name (str):
            status (PlatformProjectStatus):
            member_count (int):
            instance_count (int): 实例数（不含已清除）
            created_at (datetime.datetime):
     """

    id: str
    tenant_id: str
    tenant_slug: str
    tenant_name: str
    slug: str
    name: str
    status: PlatformProjectStatus
    member_count: int
    instance_count: int
    created_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        tenant_id = self.tenant_id

        tenant_slug = self.tenant_slug

        tenant_name = self.tenant_name

        slug = self.slug

        name = self.name

        status = self.status.value

        member_count = self.member_count

        instance_count = self.instance_count

        created_at = self.created_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "tenant_id": tenant_id,
            "tenant_slug": tenant_slug,
            "tenant_name": tenant_name,
            "slug": slug,
            "name": name,
            "status": status,
            "member_count": member_count,
            "instance_count": instance_count,
            "created_at": created_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        tenant_id = d.pop("tenant_id")

        tenant_slug = d.pop("tenant_slug")

        tenant_name = d.pop("tenant_name")

        slug = d.pop("slug")

        name = d.pop("name")

        status = PlatformProjectStatus(d.pop("status"))




        member_count = d.pop("member_count")

        instance_count = d.pop("instance_count")

        created_at = isoparse(d.pop("created_at"))




        platform_project = cls(
            id=id,
            tenant_id=tenant_id,
            tenant_slug=tenant_slug,
            tenant_name=tenant_name,
            slug=slug,
            name=name,
            status=status,
            member_count=member_count,
            instance_count=instance_count,
            created_at=created_at,
        )


        platform_project.additional_properties = d
        return platform_project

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
