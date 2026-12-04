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

T = TypeVar("T", bound="LlmFailoverUsage")



@_attrs_define
class LlmFailoverUsage:
    """ 失败切换中被替换的上游尝试（不是最后一次）的用量合计；请求行上的 Token 与费用只是最后一次尝试的。没有被替换的尝试时省略。

        Attributes:
            attempt_count (int): 被替换的尝试数
            usage_reported_count (int): 其中报告了用量的尝试数；为 0 时 Token 省略（未知，不是 0）
            input_tokens (Union[Unset, int]):
            output_tokens (Union[Unset, int]):
            cache_read_tokens (Union[Unset, int]):
            cache_write_tokens (Union[Unset, int]):
            web_search_requests (Union[Unset, int]): 被替换尝试的上游原生服务端网页搜索请求次数合计；为 0 或未报告时省略
            cost_usd (Union[Unset, str]): 有估算费用的被替换尝试的内部估算费用合计（USD）；没有时省略 Example: 0.0012.
     """

    attempt_count: int
    usage_reported_count: int
    input_tokens: Union[Unset, int] = UNSET
    output_tokens: Union[Unset, int] = UNSET
    cache_read_tokens: Union[Unset, int] = UNSET
    cache_write_tokens: Union[Unset, int] = UNSET
    web_search_requests: Union[Unset, int] = UNSET
    cost_usd: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        attempt_count = self.attempt_count

        usage_reported_count = self.usage_reported_count

        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        cache_read_tokens = self.cache_read_tokens

        cache_write_tokens = self.cache_write_tokens

        web_search_requests = self.web_search_requests

        cost_usd = self.cost_usd


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "attempt_count": attempt_count,
            "usage_reported_count": usage_reported_count,
        })
        if input_tokens is not UNSET:
            field_dict["input_tokens"] = input_tokens
        if output_tokens is not UNSET:
            field_dict["output_tokens"] = output_tokens
        if cache_read_tokens is not UNSET:
            field_dict["cache_read_tokens"] = cache_read_tokens
        if cache_write_tokens is not UNSET:
            field_dict["cache_write_tokens"] = cache_write_tokens
        if web_search_requests is not UNSET:
            field_dict["web_search_requests"] = web_search_requests
        if cost_usd is not UNSET:
            field_dict["cost_usd"] = cost_usd

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        attempt_count = d.pop("attempt_count")

        usage_reported_count = d.pop("usage_reported_count")

        input_tokens = d.pop("input_tokens", UNSET)

        output_tokens = d.pop("output_tokens", UNSET)

        cache_read_tokens = d.pop("cache_read_tokens", UNSET)

        cache_write_tokens = d.pop("cache_write_tokens", UNSET)

        web_search_requests = d.pop("web_search_requests", UNSET)

        cost_usd = d.pop("cost_usd", UNSET)

        llm_failover_usage = cls(
            attempt_count=attempt_count,
            usage_reported_count=usage_reported_count,
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            cache_read_tokens=cache_read_tokens,
            cache_write_tokens=cache_write_tokens,
            web_search_requests=web_search_requests,
            cost_usd=cost_usd,
        )


        llm_failover_usage.additional_properties = d
        return llm_failover_usage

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
