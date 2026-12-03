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
  from ..models.platform_overview_instances_by_state import (
    PlatformOverviewInstancesByState,
  )





T = TypeVar("T", bound="PlatformOverviewInstances")



@_attrs_define
class PlatformOverviewInstances:
    """ 
        Attributes:
            total (int):
            by_state (PlatformOverviewInstancesByState):
            running_cpu_millis (int):
            running_memory_bytes (int):
     """

    total: int
    by_state: 'PlatformOverviewInstancesByState'
    running_cpu_millis: int
    running_memory_bytes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.platform_overview_instances_by_state import (
          PlatformOverviewInstancesByState,
        )
        total = self.total

        by_state = self.by_state.to_dict()

        running_cpu_millis = self.running_cpu_millis

        running_memory_bytes = self.running_memory_bytes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "total": total,
            "by_state": by_state,
            "running_cpu_millis": running_cpu_millis,
            "running_memory_bytes": running_memory_bytes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.platform_overview_instances_by_state import (
          PlatformOverviewInstancesByState,
        )
        d = dict(src_dict)
        total = d.pop("total")

        by_state = PlatformOverviewInstancesByState.from_dict(d.pop("by_state"))




        running_cpu_millis = d.pop("running_cpu_millis")

        running_memory_bytes = d.pop("running_memory_bytes")

        platform_overview_instances = cls(
            total=total,
            by_state=by_state,
            running_cpu_millis=running_cpu_millis,
            running_memory_bytes=running_memory_bytes,
        )


        platform_overview_instances.additional_properties = d
        return platform_overview_instances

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
