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

from ..models.update_model_catalog_entry_request_protocols_item import (
  UpdateModelCatalogEntryRequestProtocolsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_price import ModelPrice





T = TypeVar("T", bound="UpdateModelCatalogEntryRequest")



@_attrs_define
class UpdateModelCatalogEntryRequest:
    """ 
        Attributes:
            model_slug (Union[Unset, str]):
            display_name (Union[Unset, str]):
            protocols (Union[Unset, list[UpdateModelCatalogEntryRequestProtocolsItem]]):
            context_tokens (Union[Unset, int]):
            enabled (Union[Unset, bool]):
            price (Union[Unset, ModelPrice]): 模型目录条目的价格（每百万 Token，十进制字符串，最多 10 位小数）。用于估算 LLM 用量的内部成本，不是供应商账单。四类 Token
                互不包含；缓存读写价格可省略，省略时有对应缓存 Token 的请求不计价（`unpriced`），不按输入价格猜测。
            clear_price (Union[Unset, bool]): 为 true 时删除价格（之后的请求不计价）；不能与 `price` 同时提供
     """

    model_slug: Union[Unset, str] = UNSET
    display_name: Union[Unset, str] = UNSET
    protocols: Union[Unset, list[UpdateModelCatalogEntryRequestProtocolsItem]] = UNSET
    context_tokens: Union[Unset, int] = UNSET
    enabled: Union[Unset, bool] = UNSET
    price: Union[Unset, 'ModelPrice'] = UNSET
    clear_price: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_price import ModelPrice
        model_slug = self.model_slug

        display_name = self.display_name

        protocols: Union[Unset, list[str]] = UNSET
        if not isinstance(self.protocols, Unset):
            protocols = []
            for protocols_item_data in self.protocols:
                protocols_item = protocols_item_data.value
                protocols.append(protocols_item)



        context_tokens = self.context_tokens

        enabled = self.enabled

        price: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.price, Unset):
            price = self.price.to_dict()

        clear_price = self.clear_price


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if model_slug is not UNSET:
            field_dict["model_slug"] = model_slug
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if protocols is not UNSET:
            field_dict["protocols"] = protocols
        if context_tokens is not UNSET:
            field_dict["context_tokens"] = context_tokens
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if price is not UNSET:
            field_dict["price"] = price
        if clear_price is not UNSET:
            field_dict["clear_price"] = clear_price

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_price import ModelPrice
        d = dict(src_dict)
        model_slug = d.pop("model_slug", UNSET)

        display_name = d.pop("display_name", UNSET)

        protocols = []
        _protocols = d.pop("protocols", UNSET)
        for protocols_item_data in (_protocols or []):
            protocols_item = UpdateModelCatalogEntryRequestProtocolsItem(protocols_item_data)



            protocols.append(protocols_item)


        context_tokens = d.pop("context_tokens", UNSET)

        enabled = d.pop("enabled", UNSET)

        _price = d.pop("price", UNSET)
        price: Union[Unset, ModelPrice]
        if isinstance(_price,  Unset):
            price = UNSET
        else:
            price = ModelPrice.from_dict(_price)




        clear_price = d.pop("clear_price", UNSET)

        update_model_catalog_entry_request = cls(
            model_slug=model_slug,
            display_name=display_name,
            protocols=protocols,
            context_tokens=context_tokens,
            enabled=enabled,
            price=price,
            clear_price=clear_price,
        )


        update_model_catalog_entry_request.additional_properties = d
        return update_model_catalog_entry_request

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
