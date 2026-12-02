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

from ..models.platform_tenant_usage_summary_status import (
    PlatformTenantUsageSummaryStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformTenantUsageSummary")



@_attrs_define
class PlatformTenantUsageSummary:
    """ 
        Attributes:
            id (str):
            slug (str):
            name (str):
            status (PlatformTenantUsageSummaryStatus):
            projects_count (int):
            instances_total (int):
            running_instances (int):
            running_cpu_millis (int):
            running_memory_bytes (int):
            created_at (datetime.datetime):
     """

    id: str
    slug: str
    name: str
    status: PlatformTenantUsageSummaryStatus
    projects_count: int
    instances_total: int
    running_instances: int
    running_cpu_millis: int
    running_memory_bytes: int
    created_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        slug = self.slug

        name = self.name

        status = self.status.value

        projects_count = self.projects_count

        instances_total = self.instances_total

        running_instances = self.running_instances

        running_cpu_millis = self.running_cpu_millis

        running_memory_bytes = self.running_memory_bytes

        created_at = self.created_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "slug": slug,
            "name": name,
            "status": status,
            "projects_count": projects_count,
            "instances_total": instances_total,
            "running_instances": running_instances,
            "running_cpu_millis": running_cpu_millis,
            "running_memory_bytes": running_memory_bytes,
            "created_at": created_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        slug = d.pop("slug")

        name = d.pop("name")

        status = PlatformTenantUsageSummaryStatus(d.pop("status"))




        projects_count = d.pop("projects_count")

        instances_total = d.pop("instances_total")

        running_instances = d.pop("running_instances")

        running_cpu_millis = d.pop("running_cpu_millis")

        running_memory_bytes = d.pop("running_memory_bytes")

        created_at = isoparse(d.pop("created_at"))




        platform_tenant_usage_summary = cls(
            id=id,
            slug=slug,
            name=name,
            status=status,
            projects_count=projects_count,
            instances_total=instances_total,
            running_instances=running_instances,
            running_cpu_millis=running_cpu_millis,
            running_memory_bytes=running_memory_bytes,
            created_at=created_at,
        )


        platform_tenant_usage_summary.additional_properties = d
        return platform_tenant_usage_summary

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
