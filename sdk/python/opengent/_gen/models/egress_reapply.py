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
  from ..models.egress_reapply_item import EgressReapplyItem





T = TypeVar("T", bound="EgressReapply")



@_attrs_define
class EgressReapply:
    """ 对沙箱目标上已有沙箱重新下发 tunnel 方式出站规则的结果（确认事项 106）。

        Attributes:
            target_id (str):
            driver (str):
            supported (bool): 驱动能否原地更新已有沙箱的出站规则；false 时全部实例为 `unsupported`，需要重建
            items (list['EgressReapplyItem']):
     """

    target_id: str
    driver: str
    supported: bool
    items: list['EgressReapplyItem']
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.egress_reapply_item import EgressReapplyItem
        target_id = self.target_id

        driver = self.driver

        supported = self.supported

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "target_id": target_id,
            "driver": driver,
            "supported": supported,
            "items": items,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.egress_reapply_item import EgressReapplyItem
        d = dict(src_dict)
        target_id = d.pop("target_id")

        driver = d.pop("driver")

        supported = d.pop("supported")

        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = EgressReapplyItem.from_dict(items_item_data)



            items.append(items_item)


        egress_reapply = cls(
            target_id=target_id,
            driver=driver,
            supported=supported,
            items=items,
        )


        egress_reapply.additional_properties = d
        return egress_reapply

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
