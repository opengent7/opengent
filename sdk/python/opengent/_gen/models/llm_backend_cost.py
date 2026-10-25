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

from ..models.llm_backend_cost_unit import LlmBackendCostUnit
from ..types import UNSET, Unset

T = TypeVar("T", bound="LlmBackendCost")



@_attrs_define
class LlmBackendCost:
    """ 
        Attributes:
            provider_id (str):
            provider_name (str):
            request_id (str): OpenGent 的请求 ID
            attempt_id (str): OpenGent 的尝试 ID（`lat_`）
            backend_request_id (str): 后端报告的请求 ID（`backend_trace_id`）
            started_at (datetime.datetime): 尝试开始时间
            unit (LlmBackendCostUnit): 后端金额的原始单位
            estimate_reversed (bool): 该尝试有目录估算，在这份报表中被后端费用替代（账本中的估算不删除）
            synced_at (datetime.datetime): 最近一次同步时间
            currency (Union[Unset, str]): 原始单位是美元时为 `USD`；额度点数时省略
            actual_cost (Union[Unset, str]): 后端的实际扣除（Sub2API `actual_cost`、New API 额度点数），原始单位
            standard_cost (Union[Unset, str]): 后端的标准费用（Sub2API `total_cost`，美元）
            actual_usd (Union[Unset, str]): 换算为美元的实际扣除（Sub2API 即 `actual_cost`；New API 按同步时的 QuotaPerUnit 换算，不能换算时省略）
            quota_per_unit (Union[Unset, str]): New API 换算所用的 QuotaPerUnit（没有换算时省略）
            reversed_estimate_usd (Union[Unset, str]): 被冲销的目录估算（美元）；尝试没有估算时省略
     """

    provider_id: str
    provider_name: str
    request_id: str
    attempt_id: str
    backend_request_id: str
    started_at: datetime.datetime
    unit: LlmBackendCostUnit
    estimate_reversed: bool
    synced_at: datetime.datetime
    currency: Union[Unset, str] = UNSET
    actual_cost: Union[Unset, str] = UNSET
    standard_cost: Union[Unset, str] = UNSET
    actual_usd: Union[Unset, str] = UNSET
    quota_per_unit: Union[Unset, str] = UNSET
    reversed_estimate_usd: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        provider_name = self.provider_name

        request_id = self.request_id

        attempt_id = self.attempt_id

        backend_request_id = self.backend_request_id

        started_at = self.started_at.isoformat()

        unit = self.unit.value

        estimate_reversed = self.estimate_reversed

        synced_at = self.synced_at.isoformat()

        currency = self.currency

        actual_cost = self.actual_cost

        standard_cost = self.standard_cost

        actual_usd = self.actual_usd

        quota_per_unit = self.quota_per_unit

        reversed_estimate_usd = self.reversed_estimate_usd


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "provider_name": provider_name,
            "request_id": request_id,
            "attempt_id": attempt_id,
            "backend_request_id": backend_request_id,
            "started_at": started_at,
            "unit": unit,
            "estimate_reversed": estimate_reversed,
            "synced_at": synced_at,
        })
        if currency is not UNSET:
            field_dict["currency"] = currency
        if actual_cost is not UNSET:
            field_dict["actual_cost"] = actual_cost
        if standard_cost is not UNSET:
            field_dict["standard_cost"] = standard_cost
        if actual_usd is not UNSET:
            field_dict["actual_usd"] = actual_usd
        if quota_per_unit is not UNSET:
            field_dict["quota_per_unit"] = quota_per_unit
        if reversed_estimate_usd is not UNSET:
            field_dict["reversed_estimate_usd"] = reversed_estimate_usd

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        provider_name = d.pop("provider_name")

        request_id = d.pop("request_id")

        attempt_id = d.pop("attempt_id")

        backend_request_id = d.pop("backend_request_id")

        started_at = isoparse(d.pop("started_at"))




        unit = LlmBackendCostUnit(d.pop("unit"))




        estimate_reversed = d.pop("estimate_reversed")

        synced_at = isoparse(d.pop("synced_at"))




        currency = d.pop("currency", UNSET)

        actual_cost = d.pop("actual_cost", UNSET)

        standard_cost = d.pop("standard_cost", UNSET)

        actual_usd = d.pop("actual_usd", UNSET)

        quota_per_unit = d.pop("quota_per_unit", UNSET)

        reversed_estimate_usd = d.pop("reversed_estimate_usd", UNSET)

        llm_backend_cost = cls(
            provider_id=provider_id,
            provider_name=provider_name,
            request_id=request_id,
            attempt_id=attempt_id,
            backend_request_id=backend_request_id,
            started_at=started_at,
            unit=unit,
            estimate_reversed=estimate_reversed,
            synced_at=synced_at,
            currency=currency,
            actual_cost=actual_cost,
            standard_cost=standard_cost,
            actual_usd=actual_usd,
            quota_per_unit=quota_per_unit,
            reversed_estimate_usd=reversed_estimate_usd,
        )


        llm_backend_cost.additional_properties = d
        return llm_backend_cost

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
