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
  from ..models.llm_backend_cost import LlmBackendCost
  from ..models.llm_backend_cost_total import LlmBackendCostTotal





T = TypeVar("T", bound="LlmBackendCostList")



@_attrs_define
class LlmBackendCostList:
    """ 
        Attributes:
            from_ (datetime.date):
            to (datetime.date):
            totals (list['LlmBackendCostTotal']): 按连接与原始单位的合计（筛选范围全量）
            items (list['LlmBackendCost']):
            next_page_token (Union[Unset, str]):
     """

    from_: datetime.date
    to: datetime.date
    totals: list['LlmBackendCostTotal']
    items: list['LlmBackendCost']
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_backend_cost import LlmBackendCost
        from ..models.llm_backend_cost_total import LlmBackendCostTotal
        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        totals = []
        for totals_item_data in self.totals:
            totals_item = totals_item_data.to_dict()
            totals.append(totals_item)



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
            "totals": totals,
            "items": items,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_backend_cost import LlmBackendCost
        from ..models.llm_backend_cost_total import LlmBackendCostTotal
        d = dict(src_dict)
        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        totals = []
        _totals = d.pop("totals")
        for totals_item_data in (_totals):
            totals_item = LlmBackendCostTotal.from_dict(totals_item_data)



            totals.append(totals_item)


        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = LlmBackendCost.from_dict(items_item_data)



            items.append(items_item)


        next_page_token = d.pop("next_page_token", UNSET)

        llm_backend_cost_list = cls(
            from_=from_,
            to=to,
            totals=totals,
            items=items,
            next_page_token=next_page_token,
        )


        llm_backend_cost_list.additional_properties = d
        return llm_backend_cost_list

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
