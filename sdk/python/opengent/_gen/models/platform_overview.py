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

if TYPE_CHECKING:
  from ..models.daily_usage import DailyUsage
  from ..models.platform_overview_counts import PlatformOverviewCounts
  from ..models.platform_overview_image_builds import PlatformOverviewImageBuilds
  from ..models.platform_overview_instances import PlatformOverviewInstances
  from ..models.platform_overview_targets import PlatformOverviewTargets
  from ..models.platform_tenant_usage_summary import PlatformTenantUsageSummary
  from ..models.system_status import SystemStatus





T = TypeVar("T", bound="PlatformOverview")



@_attrs_define
class PlatformOverview:
    """ 
        Attributes:
            counts (PlatformOverviewCounts):
            instances (PlatformOverviewInstances):
            targets (PlatformOverviewTargets):
            image_builds (PlatformOverviewImageBuilds):
            daily (list['DailyUsage']):
            top_tenants (list['PlatformTenantUsageSummary']):
            system_status (SystemStatus):
     """

    counts: 'PlatformOverviewCounts'
    instances: 'PlatformOverviewInstances'
    targets: 'PlatformOverviewTargets'
    image_builds: 'PlatformOverviewImageBuilds'
    daily: list['DailyUsage']
    top_tenants: list['PlatformTenantUsageSummary']
    system_status: 'SystemStatus'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.daily_usage import DailyUsage
        from ..models.platform_overview_counts import PlatformOverviewCounts
        from ..models.platform_overview_image_builds import PlatformOverviewImageBuilds
        from ..models.platform_overview_instances import PlatformOverviewInstances
        from ..models.platform_overview_targets import PlatformOverviewTargets
        from ..models.platform_tenant_usage_summary import PlatformTenantUsageSummary
        from ..models.system_status import SystemStatus
        counts = self.counts.to_dict()

        instances = self.instances.to_dict()

        targets = self.targets.to_dict()

        image_builds = self.image_builds.to_dict()

        daily = []
        for daily_item_data in self.daily:
            daily_item = daily_item_data.to_dict()
            daily.append(daily_item)



        top_tenants = []
        for top_tenants_item_data in self.top_tenants:
            top_tenants_item = top_tenants_item_data.to_dict()
            top_tenants.append(top_tenants_item)



        system_status = self.system_status.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "counts": counts,
            "instances": instances,
            "targets": targets,
            "image_builds": image_builds,
            "daily": daily,
            "top_tenants": top_tenants,
            "system_status": system_status,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.daily_usage import DailyUsage
        from ..models.platform_overview_counts import PlatformOverviewCounts
        from ..models.platform_overview_image_builds import PlatformOverviewImageBuilds
        from ..models.platform_overview_instances import PlatformOverviewInstances
        from ..models.platform_overview_targets import PlatformOverviewTargets
        from ..models.platform_tenant_usage_summary import PlatformTenantUsageSummary
        from ..models.system_status import SystemStatus
        d = dict(src_dict)
        counts = PlatformOverviewCounts.from_dict(d.pop("counts"))




        instances = PlatformOverviewInstances.from_dict(d.pop("instances"))




        targets = PlatformOverviewTargets.from_dict(d.pop("targets"))




        image_builds = PlatformOverviewImageBuilds.from_dict(d.pop("image_builds"))




        daily = []
        _daily = d.pop("daily")
        for daily_item_data in (_daily):
            daily_item = DailyUsage.from_dict(daily_item_data)



            daily.append(daily_item)


        top_tenants = []
        _top_tenants = d.pop("top_tenants")
        for top_tenants_item_data in (_top_tenants):
            top_tenants_item = PlatformTenantUsageSummary.from_dict(top_tenants_item_data)



            top_tenants.append(top_tenants_item)


        system_status = SystemStatus.from_dict(d.pop("system_status"))




        platform_overview = cls(
            counts=counts,
            instances=instances,
            targets=targets,
            image_builds=image_builds,
            daily=daily,
            top_tenants=top_tenants,
            system_status=system_status,
        )


        platform_overview.additional_properties = d
        return platform_overview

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
