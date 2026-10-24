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
  from ..models.model_virtual_key import ModelVirtualKey
  from ..models.model_virtual_key_policy import ModelVirtualKeyPolicy





T = TypeVar("T", bound="ModelVirtualKeyList")



@_attrs_define
class ModelVirtualKeyList:
    """ 
        Attributes:
            items (list['ModelVirtualKey']):
            policy (ModelVirtualKeyPolicy):
            next_page_token (Union[Unset, str]):
     """

    items: list['ModelVirtualKey']
    policy: 'ModelVirtualKeyPolicy'
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_virtual_key import ModelVirtualKey
        from ..models.model_virtual_key_policy import ModelVirtualKeyPolicy
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        policy = self.policy.to_dict()

        next_page_token = self.next_page_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "policy": policy,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_virtual_key import ModelVirtualKey
        from ..models.model_virtual_key_policy import ModelVirtualKeyPolicy
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = ModelVirtualKey.from_dict(items_item_data)



            items.append(items_item)


        policy = ModelVirtualKeyPolicy.from_dict(d.pop("policy"))




        next_page_token = d.pop("next_page_token", UNSET)

        model_virtual_key_list = cls(
            items=items,
            policy=policy,
            next_page_token=next_page_token,
        )


        model_virtual_key_list.additional_properties = d
        return model_virtual_key_list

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
