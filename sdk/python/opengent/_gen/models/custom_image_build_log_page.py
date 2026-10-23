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
  from ..models.custom_image_build_log_chunk import CustomImageBuildLogChunk





T = TypeVar("T", bound="CustomImageBuildLogPage")



@_attrs_define
class CustomImageBuildLogPage:
    """ 
        Attributes:
            items (list['CustomImageBuildLogChunk']):
            next_seq (int): 下一页的 after_seq
            complete (bool): 构建已结束且没有更多日志
            truncated (bool): 日志超过上限，之后的输出被丢弃
            status (str): 构建当前状态
     """

    items: list['CustomImageBuildLogChunk']
    next_seq: int
    complete: bool
    truncated: bool
    status: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_build_log_chunk import CustomImageBuildLogChunk
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        next_seq = self.next_seq

        complete = self.complete

        truncated = self.truncated

        status = self.status


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "next_seq": next_seq,
            "complete": complete,
            "truncated": truncated,
            "status": status,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_build_log_chunk import CustomImageBuildLogChunk
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = CustomImageBuildLogChunk.from_dict(items_item_data)



            items.append(items_item)


        next_seq = d.pop("next_seq")

        complete = d.pop("complete")

        truncated = d.pop("truncated")

        status = d.pop("status")

        custom_image_build_log_page = cls(
            items=items,
            next_seq=next_seq,
            complete=complete,
            truncated=truncated,
            status=status,
        )


        custom_image_build_log_page.additional_properties = d
        return custom_image_build_log_page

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
