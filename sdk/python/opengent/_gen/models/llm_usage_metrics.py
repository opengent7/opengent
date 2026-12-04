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

T = TypeVar("T", bound="LlmUsageMetrics")



@_attrs_define
class LlmUsageMetrics:
    """ 一组 LLM 请求的合计。Token 来自报告了用量的请求（`usage_reported_count` 条）与失败切换中被替换、报告了用量的上游尝试
    （归属该尝试的连接），其余的 Token 未知（不是 0）。

        Attributes:
            request_count (int): 业务请求数（按请求终态计，失败切换不重复计数）
            attempt_count (int): 上游尝试数（模型网关路径，失败切换的每次尝试都计；代换路径不计）。按连接分组时，被替换的尝试计入它所在的连接，
                该连接的请求数不增加。
            failed_count (int):
            denied_count (int):
            aborted_count (int):
            usage_reported_count (int):
            input_tokens (int):
            output_tokens (int):
            cache_read_tokens (int):
            cache_write_tokens (int):
            avg_latency_ms (float):
            web_search_requests (Union[Unset, int]): 上游原生服务端网页搜索请求次数合计（D-076 / D-122，来自
                `usage.server_tool_use.web_search_requests`）
     """

    request_count: int
    attempt_count: int
    failed_count: int
    denied_count: int
    aborted_count: int
    usage_reported_count: int
    input_tokens: int
    output_tokens: int
    cache_read_tokens: int
    cache_write_tokens: int
    avg_latency_ms: float
    web_search_requests: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        request_count = self.request_count

        attempt_count = self.attempt_count

        failed_count = self.failed_count

        denied_count = self.denied_count

        aborted_count = self.aborted_count

        usage_reported_count = self.usage_reported_count

        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        cache_read_tokens = self.cache_read_tokens

        cache_write_tokens = self.cache_write_tokens

        avg_latency_ms = self.avg_latency_ms

        web_search_requests = self.web_search_requests


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "request_count": request_count,
            "attempt_count": attempt_count,
            "failed_count": failed_count,
            "denied_count": denied_count,
            "aborted_count": aborted_count,
            "usage_reported_count": usage_reported_count,
            "input_tokens": input_tokens,
            "output_tokens": output_tokens,
            "cache_read_tokens": cache_read_tokens,
            "cache_write_tokens": cache_write_tokens,
            "avg_latency_ms": avg_latency_ms,
        })
        if web_search_requests is not UNSET:
            field_dict["web_search_requests"] = web_search_requests

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        request_count = d.pop("request_count")

        attempt_count = d.pop("attempt_count")

        failed_count = d.pop("failed_count")

        denied_count = d.pop("denied_count")

        aborted_count = d.pop("aborted_count")

        usage_reported_count = d.pop("usage_reported_count")

        input_tokens = d.pop("input_tokens")

        output_tokens = d.pop("output_tokens")

        cache_read_tokens = d.pop("cache_read_tokens")

        cache_write_tokens = d.pop("cache_write_tokens")

        avg_latency_ms = d.pop("avg_latency_ms")

        web_search_requests = d.pop("web_search_requests", UNSET)

        llm_usage_metrics = cls(
            request_count=request_count,
            attempt_count=attempt_count,
            failed_count=failed_count,
            denied_count=denied_count,
            aborted_count=aborted_count,
            usage_reported_count=usage_reported_count,
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            cache_read_tokens=cache_read_tokens,
            cache_write_tokens=cache_write_tokens,
            avg_latency_ms=avg_latency_ms,
            web_search_requests=web_search_requests,
        )


        llm_usage_metrics.additional_properties = d
        return llm_usage_metrics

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
