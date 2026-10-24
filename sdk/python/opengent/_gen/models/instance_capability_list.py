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
  from ..models.instance_capability import InstanceCapability





T = TypeVar("T", bound="InstanceCapabilityList")



@_attrs_define
class InstanceCapabilityList:
    """ 
        Attributes:
            items (list['InstanceCapability']):
            managed_only (bool): 实例是否处于"仅托管条目"模式（PRD §9.8）：为 `true` 时每次同步移除成员自行添加的 Skill、MCP 与插件，只保留 `items` 中的平台条目。
                与 Runtime Agent 同步计划的 `managed_only` 用同一规则计算（目前为租户安全策略 `allow_member_capabilities=false`），
                成员客户端以它为准，不需要读取租户策略。
     """

    items: list['InstanceCapability']
    managed_only: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_capability import InstanceCapability
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        managed_only = self.managed_only


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "managed_only": managed_only,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_capability import InstanceCapability
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = InstanceCapability.from_dict(items_item_data)



            items.append(items_item)


        managed_only = d.pop("managed_only")

        instance_capability_list = cls(
            items=items,
            managed_only=managed_only,
        )


        instance_capability_list.additional_properties = d
        return instance_capability_list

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
