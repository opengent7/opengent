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

from ..models.model_gateway_usage_total_period import ModelGatewayUsageTotalPeriod
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_backend_cost import ModelGatewayBackendCost





T = TypeVar("T", bound="ModelGatewayUsageTotal")



@_attrs_define
class ModelGatewayUsageTotal:
    """ 
        Attributes:
            requests (int):
            input_tokens (int):
            output_tokens (int):
            cache_read_tokens (int):
            cache_write_tokens (int):
            total_tokens (int):
            period (ModelGatewayUsageTotalPeriod): 今天、全部、读取范围（`from`–`to`）内的合计，或后端进程启动以来（CLIProxyAPI 的计数只在内存中）
            failed_requests (Union[Unset, int]): 其中失败的请求数（只有 CLIProxyAPI 按凭据上报）
            costs (Union[Unset, list['ModelGatewayBackendCost']]):
     """

    requests: int
    input_tokens: int
    output_tokens: int
    cache_read_tokens: int
    cache_write_tokens: int
    total_tokens: int
    period: ModelGatewayUsageTotalPeriod
    failed_requests: Union[Unset, int] = UNSET
    costs: Union[Unset, list['ModelGatewayBackendCost']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_backend_cost import ModelGatewayBackendCost
        requests = self.requests

        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        cache_read_tokens = self.cache_read_tokens

        cache_write_tokens = self.cache_write_tokens

        total_tokens = self.total_tokens

        period = self.period.value

        failed_requests = self.failed_requests

        costs: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.costs, Unset):
            costs = []
            for costs_item_data in self.costs:
                costs_item = costs_item_data.to_dict()
                costs.append(costs_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "requests": requests,
            "input_tokens": input_tokens,
            "output_tokens": output_tokens,
            "cache_read_tokens": cache_read_tokens,
            "cache_write_tokens": cache_write_tokens,
            "total_tokens": total_tokens,
            "period": period,
        })
        if failed_requests is not UNSET:
            field_dict["failed_requests"] = failed_requests
        if costs is not UNSET:
            field_dict["costs"] = costs

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_backend_cost import ModelGatewayBackendCost
        d = dict(src_dict)
        requests = d.pop("requests")

        input_tokens = d.pop("input_tokens")

        output_tokens = d.pop("output_tokens")

        cache_read_tokens = d.pop("cache_read_tokens")

        cache_write_tokens = d.pop("cache_write_tokens")

        total_tokens = d.pop("total_tokens")

        period = ModelGatewayUsageTotalPeriod(d.pop("period"))




        failed_requests = d.pop("failed_requests", UNSET)

        costs = []
        _costs = d.pop("costs", UNSET)
        for costs_item_data in (_costs or []):
            costs_item = ModelGatewayBackendCost.from_dict(costs_item_data)



            costs.append(costs_item)


        model_gateway_usage_total = cls(
            requests=requests,
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            cache_read_tokens=cache_read_tokens,
            cache_write_tokens=cache_write_tokens,
            total_tokens=total_tokens,
            period=period,
            failed_requests=failed_requests,
            costs=costs,
        )


        model_gateway_usage_total.additional_properties = d
        return model_gateway_usage_total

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
