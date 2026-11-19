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
  from ..models.instance_stats_by_state import InstanceStatsByState





T = TypeVar("T", bound="InstanceStats")



@_attrs_define
class InstanceStats:
    """ 
        Attributes:
            total (int): 实例总数（不含已清除） Example: 12.
            by_state (InstanceStatsByState): 各状态的实例数；没有实例的状态不出现 Example: {'running': 7, 'hibernated': 4}.
     """

    total: int
    by_state: 'InstanceStatsByState'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_stats_by_state import InstanceStatsByState
        total = self.total

        by_state = self.by_state.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "total": total,
            "by_state": by_state,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_stats_by_state import InstanceStatsByState
        d = dict(src_dict)
        total = d.pop("total")

        by_state = InstanceStatsByState.from_dict(d.pop("by_state"))




        instance_stats = cls(
            total=total,
            by_state=by_state,
        )


        instance_stats.additional_properties = d
        return instance_stats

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
