from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.llm_cost_total_currency import LlmCostTotalCurrency
from ..types import UNSET, Unset

T = TypeVar("T", bound="LlmCostTotal")



@_attrs_define
class LlmCostTotal:
    """ 
        Attributes:
            currency (LlmCostTotalCurrency):  Default: LlmCostTotalCurrency.USD.
            amount (str): 估算金额（十进制字符串，最多 12 位小数）
            request_count (int): 有估算费用的请求数（金额另含失败切换中被替换、有估算费用的尝试，它们不计入请求数）
     """

    amount: str
    request_count: int
    currency: LlmCostTotalCurrency = LlmCostTotalCurrency.USD
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        currency = self.currency.value

        amount = self.amount

        request_count = self.request_count


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "currency": currency,
            "amount": amount,
            "request_count": request_count,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        currency = LlmCostTotalCurrency(d.pop("currency"))




        amount = d.pop("amount")

        request_count = d.pop("request_count")

        llm_cost_total = cls(
            currency=currency,
            amount=amount,
            request_count=request_count,
        )


        llm_cost_total.additional_properties = d
        return llm_cost_total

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
