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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_price_currency import ModelPriceCurrency
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelPrice")



@_attrs_define
class ModelPrice:
    """ 模型目录条目的价格（每百万 Token，十进制字符串，最多 10 位小数）。用于估算 LLM 用量的内部成本，不是供应商账单。四类 Token
    互不包含；缓存读写价格可省略，省略时有对应缓存 Token 的请求不计价（`unpriced`），不按输入价格猜测。

        Attributes:
            input_per_mtok (str):  Example: 3.
            output_per_mtok (str):  Example: 15.
            currency (Union[Unset, ModelPriceCurrency]): 估算费用统一使用美元；省略时为 USD Default: ModelPriceCurrency.USD. Example: USD.
            cache_read_per_mtok (Union[Unset, str]):  Example: 0.3.
            cache_write_per_mtok (Union[Unset, str]):  Example: 3.75.
     """

    input_per_mtok: str
    output_per_mtok: str
    currency: Union[Unset, ModelPriceCurrency] = ModelPriceCurrency.USD
    cache_read_per_mtok: Union[Unset, str] = UNSET
    cache_write_per_mtok: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        input_per_mtok = self.input_per_mtok

        output_per_mtok = self.output_per_mtok

        currency: Union[Unset, str] = UNSET
        if not isinstance(self.currency, Unset):
            currency = self.currency.value


        cache_read_per_mtok = self.cache_read_per_mtok

        cache_write_per_mtok = self.cache_write_per_mtok


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "input_per_mtok": input_per_mtok,
            "output_per_mtok": output_per_mtok,
        })
        if currency is not UNSET:
            field_dict["currency"] = currency
        if cache_read_per_mtok is not UNSET:
            field_dict["cache_read_per_mtok"] = cache_read_per_mtok
        if cache_write_per_mtok is not UNSET:
            field_dict["cache_write_per_mtok"] = cache_write_per_mtok

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        input_per_mtok = d.pop("input_per_mtok")

        output_per_mtok = d.pop("output_per_mtok")

        _currency = d.pop("currency", UNSET)
        currency: Union[Unset, ModelPriceCurrency]
        if isinstance(_currency,  Unset):
            currency = UNSET
        else:
            currency = ModelPriceCurrency(_currency)




        cache_read_per_mtok = d.pop("cache_read_per_mtok", UNSET)

        cache_write_per_mtok = d.pop("cache_write_per_mtok", UNSET)

        model_price = cls(
            input_per_mtok=input_per_mtok,
            output_per_mtok=output_per_mtok,
            currency=currency,
            cache_read_per_mtok=cache_read_per_mtok,
            cache_write_per_mtok=cache_write_per_mtok,
        )


        model_price.additional_properties = d
        return model_price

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
