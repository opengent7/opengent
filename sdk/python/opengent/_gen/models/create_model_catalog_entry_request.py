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

from ..models.create_model_catalog_entry_request_protocols_item import (
  CreateModelCatalogEntryRequestProtocolsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_price import ModelPrice





T = TypeVar("T", bound="CreateModelCatalogEntryRequest")



@_attrs_define
class CreateModelCatalogEntryRequest:
    """ 
        Attributes:
            backend_model (str):
            model_slug (str):
            protocols (list[CreateModelCatalogEntryRequestProtocolsItem]):
            backend_route_ref (Union[Unset, str]):
            display_name (Union[Unset, str]):
            context_tokens (Union[Unset, int]):
            enabled (Union[Unset, bool]):
            price (Union[Unset, ModelPrice]): 模型目录条目的价格（每百万 Token，十进制字符串，最多 10 位小数）。用于估算 LLM 用量的内部成本，不是供应商账单。四类 Token
                互不包含；缓存读写价格可省略，省略时有对应缓存 Token 的请求不计价（`unpriced`），不按输入价格猜测。
     """

    backend_model: str
    model_slug: str
    protocols: list[CreateModelCatalogEntryRequestProtocolsItem]
    backend_route_ref: Union[Unset, str] = UNSET
    display_name: Union[Unset, str] = UNSET
    context_tokens: Union[Unset, int] = UNSET
    enabled: Union[Unset, bool] = UNSET
    price: Union[Unset, 'ModelPrice'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_price import ModelPrice
        backend_model = self.backend_model

        model_slug = self.model_slug

        protocols = []
        for protocols_item_data in self.protocols:
            protocols_item = protocols_item_data.value
            protocols.append(protocols_item)



        backend_route_ref = self.backend_route_ref

        display_name = self.display_name

        context_tokens = self.context_tokens

        enabled = self.enabled

        price: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.price, Unset):
            price = self.price.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "backend_model": backend_model,
            "model_slug": model_slug,
            "protocols": protocols,
        })
        if backend_route_ref is not UNSET:
            field_dict["backend_route_ref"] = backend_route_ref
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if context_tokens is not UNSET:
            field_dict["context_tokens"] = context_tokens
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if price is not UNSET:
            field_dict["price"] = price

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_price import ModelPrice
        d = dict(src_dict)
        backend_model = d.pop("backend_model")

        model_slug = d.pop("model_slug")

        protocols = []
        _protocols = d.pop("protocols")
        for protocols_item_data in (_protocols):
            protocols_item = CreateModelCatalogEntryRequestProtocolsItem(protocols_item_data)



            protocols.append(protocols_item)


        backend_route_ref = d.pop("backend_route_ref", UNSET)

        display_name = d.pop("display_name", UNSET)

        context_tokens = d.pop("context_tokens", UNSET)

        enabled = d.pop("enabled", UNSET)

        _price = d.pop("price", UNSET)
        price: Union[Unset, ModelPrice]
        if isinstance(_price,  Unset):
            price = UNSET
        else:
            price = ModelPrice.from_dict(_price)




        create_model_catalog_entry_request = cls(
            backend_model=backend_model,
            model_slug=model_slug,
            protocols=protocols,
            backend_route_ref=backend_route_ref,
            display_name=display_name,
            context_tokens=context_tokens,
            enabled=enabled,
            price=price,
        )


        create_model_catalog_entry_request.additional_properties = d
        return create_model_catalog_entry_request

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
