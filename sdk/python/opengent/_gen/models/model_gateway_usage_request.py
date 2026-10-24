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
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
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

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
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
