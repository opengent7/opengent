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
  from ..models.set_instance_capabilities_request_items_item import (
    SetInstanceCapabilitiesRequestItemsItem,
  )





T = TypeVar("T", bound="SetInstanceCapabilitiesRequest")



@_attrs_define
class SetInstanceCapabilitiesRequest:
    """ 
        Attributes:
            items (list['SetInstanceCapabilitiesRequestItemsItem']):
     """

    items: list['SetInstanceCapabilitiesRequestItemsItem']
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.set_instance_capabilities_request_items_item import (
          SetInstanceCapabilitiesRequestItemsItem,
        )
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.set_instance_capabilities_request_items_item import (
          SetInstanceCapabilitiesRequestItemsItem,
        )
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = SetInstanceCapabilitiesRequestItemsItem.from_dict(items_item_data)



            items.append(items_item)


        set_instance_capabilities_request = cls(
            items=items,
        )


        set_instance_capabilities_request.additional_properties = d
        return set_instance_capabilities_request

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
