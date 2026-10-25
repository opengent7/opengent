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

from ..models.llm_backend_cost_total_unit import LlmBackendCostTotalUnit
from ..types import UNSET, Unset

T = TypeVar("T", bound="LlmBackendCostTotal")



@_attrs_define
class LlmBackendCostTotal:
    """ 
        Attributes:
            provider_id (str):
            provider_name (str): 连接名称；连接已删除时为 ID
            unit (LlmBackendCostTotalUnit):
            record_count (int):
            actual_cost (Union[Unset, str]): 实际扣除合计（原始单位，十进制字符串）
            standard_cost (Union[Unset, str]): 标准费用合计（美元，只有 Sub2API）
            actual_usd (Union[Unset, str]): 换算为美元的实际扣除合计（只含能换算的记录）
            reversed_estimate_usd (Union[Unset, str]): 这些尝试被冲销的目录估算合计（美元；没有估算的尝试不计）
     """

    provider_id: str
    provider_name: str
    unit: LlmBackendCostTotalUnit
    record_count: int
    actual_cost: Union[Unset, str] = UNSET
    standard_cost: Union[Unset, str] = UNSET
    actual_usd: Union[Unset, str] = UNSET
    reversed_estimate_usd: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        provider_name = self.provider_name

        unit = self.unit.value

        record_count = self.record_count

        actual_cost = self.actual_cost

        standard_cost = self.standard_cost

        actual_usd = self.actual_usd

        reversed_estimate_usd = self.reversed_estimate_usd


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "provider_name": provider_name,
            "unit": unit,
            "record_count": record_count,
        })
        if actual_cost is not UNSET:
            field_dict["actual_cost"] = actual_cost
        if standard_cost is not UNSET:
            field_dict["standard_cost"] = standard_cost
        if actual_usd is not UNSET:
            field_dict["actual_usd"] = actual_usd
        if reversed_estimate_usd is not UNSET:
            field_dict["reversed_estimate_usd"] = reversed_estimate_usd

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        provider_name = d.pop("provider_name")

        unit = LlmBackendCostTotalUnit(d.pop("unit"))




        record_count = d.pop("record_count")

        actual_cost = d.pop("actual_cost", UNSET)

        standard_cost = d.pop("standard_cost", UNSET)

        actual_usd = d.pop("actual_usd", UNSET)

        reversed_estimate_usd = d.pop("reversed_estimate_usd", UNSET)

        llm_backend_cost_total = cls(
            provider_id=provider_id,
            provider_name=provider_name,
            unit=unit,
            record_count=record_count,
            actual_cost=actual_cost,
            standard_cost=standard_cost,
            actual_usd=actual_usd,
            reversed_estimate_usd=reversed_estimate_usd,
        )


        llm_backend_cost_total.additional_properties = d
        return llm_backend_cost_total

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
