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
  from ..models.runtime_verification import RuntimeVerification





T = TypeVar("T", bound="ListRuntimeVerificationsResponse200")



@_attrs_define
class ListRuntimeVerificationsResponse200:
    """ 
        Attributes:
            items (list['RuntimeVerification']):
            next_page_token (Union[Unset, str]):
     """

    items: list['RuntimeVerification']
    next_page_token: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.runtime_verification import RuntimeVerification
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        next_page_token = self.next_page_token


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
        })
        if next_page_token is not UNSET:
            field_dict["next_page_token"] = next_page_token

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.runtime_verification import RuntimeVerification
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = RuntimeVerification.from_dict(items_item_data)



            items.append(items_item)


        next_page_token = d.pop("next_page_token", UNSET)

        list_runtime_verifications_response_200 = cls(
            items=items,
            next_page_token=next_page_token,
        )


        list_runtime_verifications_response_200.additional_properties = d
        return list_runtime_verifications_response_200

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
