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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.egress_rule_request import EgressRuleRequest





T = TypeVar("T", bound="EgressRuleRequestList")



@_attrs_define
class EgressRuleRequestList:
    """ 
        Example:
            {'items': [{'id': 'egq_01j9z3k6x8q2w5e7r9t1y3u5i7', 'project_id': 'prj_01j9z3k6x8q2w5e7r9t1y3u5i7',
                'requested_by': 'usr_01j9z4a1b2c3d4e5f6g7h8j9k0', 'domain': 'registry.npmjs.org', 'cidr': '', 'ports': [443],
                'reason': 'Install npm packages during builds', 'status': 'pending', 'private': False, 'decision_reason': '',
                'created_at': '2026-10-25T08:00:00Z'}]}

        Attributes:
            items (list['EgressRuleRequest']):
            next_page_token (Union[Unset, str]):
            total (Union[Unset, int]): 符合筛选条件的申请总数（只在 `include_total=true` 时返回）
     """

    items: list['EgressRuleRequest']
    next_page_token: Union[Unset, str] = UNSET
    total: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.egress_rule_request import EgressRuleRequest
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        next_page_token = self.next_page_token

        total = self.total


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token
        if total is not UNSET:
            field_dict["total"] = total

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.egress_rule_request import EgressRuleRequest
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = EgressRuleRequest.from_dict(items_item_data)



            items.append(items_item)


        next_page_token = d.pop("next_page_token", UNSET)

        total = d.pop("total", UNSET)

        egress_rule_request_list = cls(
            items=items,
            next_page_token=next_page_token,
            total=total,
        )


        egress_rule_request_list.additional_properties = d
        return egress_rule_request_list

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
