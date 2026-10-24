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
  from ..models.sandbox_driver import SandboxDriver





T = TypeVar("T", bound="SandboxDriverList")



@_attrs_define
class SandboxDriverList:
    """ 
        Attributes:
            items (list['SandboxDriver']):
            relay_available (bool): 部署是否配置了公网中继地址（`tunnel.relay_entry`），即沙箱目标能否选择 `platform_entry=relay`
            relay_selectable (bool): 当前调用者能否选择 `platform_entry=relay`（部署配置了中继，且中继设置 `platform_entry_chooser` 允许，见
                `getRelaySettings`）
     """

    items: list['SandboxDriver']
    relay_available: bool
    relay_selectable: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_driver import SandboxDriver
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        relay_available = self.relay_available

        relay_selectable = self.relay_selectable


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "relay_available": relay_available,
            "relay_selectable": relay_selectable,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_driver import SandboxDriver
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = SandboxDriver.from_dict(items_item_data)



            items.append(items_item)


        relay_available = d.pop("relay_available")

        relay_selectable = d.pop("relay_selectable")

        sandbox_driver_list = cls(
            items=items,
            relay_available=relay_available,
            relay_selectable=relay_selectable,
        )


        sandbox_driver_list.additional_properties = d
        return sandbox_driver_list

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
