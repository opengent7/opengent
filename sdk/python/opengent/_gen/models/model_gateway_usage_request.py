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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_backend_cost import ModelGatewayBackendCost





T = TypeVar("T", bound="ModelGatewayUsageRequest")



@_attrs_define
class ModelGatewayUsageRequest:
    """ 后端上报的一条请求（白名单字段；日志正文、IP、用户名等不返回）

        Attributes:
            request_id (str): 后端的请求 ID（与 OpenGent 尝试记录的 `backend_trace_id` 相同）
            created_at (datetime.datetime):
            prompt_tokens (int):
            completion_tokens (int):
            use_time_seconds (int):
            is_stream (bool):
            model (Union[Unset, str]):
            group (Union[Unset, str]):
            token_id (Union[Unset, int]): 后端推理令牌的 ID
            quota (Union[Unset, str]): 扣除的额度（后端原值，单位见 `unit`）
            cache_read_tokens (Union[Unset, int]):
            cache_write_tokens (Union[Unset, int]):
            costs (Union[Unset, list['ModelGatewayBackendCost']]): 按口径分列的费用（Sub2API：`standard` 标准费用、`actual` 倍率后实际扣除，美元）
            account_id (Union[Unset, str]): 服务该请求的上游账户（摘要，与 `external-accounts` 的 `id` 相同；Sub2API）
            duration_ms (Union[Unset, int]):
     """

    request_id: str
    created_at: datetime.datetime
    prompt_tokens: int
    completion_tokens: int
    use_time_seconds: int
    is_stream: bool
    model: Union[Unset, str] = UNSET
    group: Union[Unset, str] = UNSET
    token_id: Union[Unset, int] = UNSET
    quota: Union[Unset, str] = UNSET
    cache_read_tokens: Union[Unset, int] = UNSET
    cache_write_tokens: Union[Unset, int] = UNSET
    costs: Union[Unset, list['ModelGatewayBackendCost']] = UNSET
    account_id: Union[Unset, str] = UNSET
    duration_ms: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_backend_cost import ModelGatewayBackendCost
        request_id = self.request_id

        created_at = self.created_at.isoformat()

        prompt_tokens = self.prompt_tokens

        completion_tokens = self.completion_tokens

        use_time_seconds = self.use_time_seconds

        is_stream = self.is_stream

        model = self.model

        group = self.group

        token_id = self.token_id

        quota = self.quota

        cache_read_tokens = self.cache_read_tokens

        cache_write_tokens = self.cache_write_tokens

        costs: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.costs, Unset):
            costs = []
            for costs_item_data in self.costs:
                costs_item = costs_item_data.to_dict()
                costs.append(costs_item)



        account_id = self.account_id

        duration_ms = self.duration_ms


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "request_id": request_id,
            "created_at": created_at,
            "prompt_tokens": prompt_tokens,
            "completion_tokens": completion_tokens,
            "use_time_seconds": use_time_seconds,
            "is_stream": is_stream,
        })
        if model is not UNSET:
            field_dict["model"] = model
        if group is not UNSET:
            field_dict["group"] = group
        if token_id is not UNSET:
            field_dict["token_id"] = token_id
        if quota is not UNSET:
            field_dict["quota"] = quota
        if cache_read_tokens is not UNSET:
            field_dict["cache_read_tokens"] = cache_read_tokens
        if cache_write_tokens is not UNSET:
            field_dict["cache_write_tokens"] = cache_write_tokens
        if costs is not UNSET:
            field_dict["costs"] = costs
        if account_id is not UNSET:
            field_dict["account_id"] = account_id
        if duration_ms is not UNSET:
            field_dict["duration_ms"] = duration_ms

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_backend_cost import ModelGatewayBackendCost
        d = dict(src_dict)
        request_id = d.pop("request_id")

        created_at = isoparse(d.pop("created_at"))




        prompt_tokens = d.pop("prompt_tokens")

        completion_tokens = d.pop("completion_tokens")

        use_time_seconds = d.pop("use_time_seconds")

        is_stream = d.pop("is_stream")

        model = d.pop("model", UNSET)

        group = d.pop("group", UNSET)

        token_id = d.pop("token_id", UNSET)

        quota = d.pop("quota", UNSET)

        cache_read_tokens = d.pop("cache_read_tokens", UNSET)

        cache_write_tokens = d.pop("cache_write_tokens", UNSET)

        costs = []
        _costs = d.pop("costs", UNSET)
        for costs_item_data in (_costs or []):
            costs_item = ModelGatewayBackendCost.from_dict(costs_item_data)



            costs.append(costs_item)


        account_id = d.pop("account_id", UNSET)

        duration_ms = d.pop("duration_ms", UNSET)

        model_gateway_usage_request = cls(
            request_id=request_id,
            created_at=created_at,
            prompt_tokens=prompt_tokens,
            completion_tokens=completion_tokens,
            use_time_seconds=use_time_seconds,
            is_stream=is_stream,
            model=model,
            group=group,
            token_id=token_id,
            quota=quota,
            cache_read_tokens=cache_read_tokens,
            cache_write_tokens=cache_write_tokens,
            costs=costs,
            account_id=account_id,
            duration_ms=duration_ms,
        )


        model_gateway_usage_request.additional_properties = d
        return model_gateway_usage_request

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
