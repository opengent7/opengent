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
  Union,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.llm_usage_request import LlmUsageRequest





T = TypeVar("T", bound="LlmUsageRequestList")



@_attrs_define
class LlmUsageRequestList:
    """ 
        Attributes:
            from_ (datetime.date):
            to (datetime.date):
            tz (str):
            items (list['LlmUsageRequest']):
            next_page_token (Union[Unset, str]): 下一页游标；没有下一页时省略
     """

    from_: datetime.date
    to: datetime.date
    tz: str
    items: list['LlmUsageRequest']
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_usage_request import LlmUsageRequest
        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        tz = self.tz

        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        next_page_token = self.next_page_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "from": from_,
            "to": to,
            "tz": tz,
            "items": items,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_usage_request import LlmUsageRequest
        d = dict(src_dict)
        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        tz = d.pop("tz")

        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = LlmUsageRequest.from_dict(items_item_data)



            items.append(items_item)


        next_page_token = d.pop("next_page_token", UNSET)

        llm_usage_request_list = cls(
            from_=from_,
            to=to,
            tz=tz,
            items=items,
            next_page_token=next_page_token,
        )


        llm_usage_request_list.additional_properties = d
        return llm_usage_request_list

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
