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

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayReconciliationFigures")



@_attrs_define
class ModelGatewayReconciliationFigures:
    """ 一边的数字：OpenGent 的 Token 与目录估算费用（美元），或后端上报的 Token、标准费用（美元，Sub2API）与实际扣除（后端单位）。未知的省略。

        Attributes:
            input_tokens (Union[Unset, int]):
            output_tokens (Union[Unset, int]):
            cache_read_tokens (Union[Unset, int]):
            cache_write_tokens (Union[Unset, int]):
            cost (Union[Unset, str]):
            actual_cost (Union[Unset, str]):
     """

    input_tokens: Union[Unset, int] = UNSET
    output_tokens: Union[Unset, int] = UNSET
    cache_read_tokens: Union[Unset, int] = UNSET
    cache_write_tokens: Union[Unset, int] = UNSET
    cost: Union[Unset, str] = UNSET
    actual_cost: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        cache_read_tokens = self.cache_read_tokens

        cache_write_tokens = self.cache_write_tokens

        cost = self.cost

        actual_cost = self.actual_cost


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if input_tokens is not UNSET:
            field_dict["input_tokens"] = input_tokens
        if output_tokens is not UNSET:
            field_dict["output_tokens"] = output_tokens
        if cache_read_tokens is not UNSET:
            field_dict["cache_read_tokens"] = cache_read_tokens
        if cache_write_tokens is not UNSET:
            field_dict["cache_write_tokens"] = cache_write_tokens
        if cost is not UNSET:
            field_dict["cost"] = cost
        if actual_cost is not UNSET:
            field_dict["actual_cost"] = actual_cost

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        input_tokens = d.pop("input_tokens", UNSET)

        output_tokens = d.pop("output_tokens", UNSET)

        cache_read_tokens = d.pop("cache_read_tokens", UNSET)

        cache_write_tokens = d.pop("cache_write_tokens", UNSET)

        cost = d.pop("cost", UNSET)

        actual_cost = d.pop("actual_cost", UNSET)

        model_gateway_reconciliation_figures = cls(
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            cache_read_tokens=cache_read_tokens,
            cache_write_tokens=cache_write_tokens,
            cost=cost,
            actual_cost=actual_cost,
        )


        model_gateway_reconciliation_figures.additional_properties = d
        return model_gateway_reconciliation_figures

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
