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

from ..models.llm_usage_request_app import LlmUsageRequestApp
from ..models.llm_usage_request_client_protocol import LlmUsageRequestClientProtocol
from ..models.llm_usage_request_error_class import LlmUsageRequestErrorClass
from ..models.llm_usage_request_protocol_path import LlmUsageRequestProtocolPath
from ..models.llm_usage_request_status import LlmUsageRequestStatus
from ..models.llm_usage_request_usage_status import LlmUsageRequestUsageStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.llm_failover_usage import LlmFailoverUsage





T = TypeVar("T", bound="LlmUsageRequest")



@_attrs_define
class LlmUsageRequest:
    """ 一个 LLM 请求的终态元数据（不含正文、密钥、连接账户与上游响应 ID）。未知的值省略。

        Attributes:
            request_id (str): 平台为请求分配的 ID
            occurred_at (datetime.datetime): 请求结束的时间
            project_id (str):
            project_label (str): 项目名；项目已删除时为 ID
            user_id (str):
            member_label (str): 成员（名字 <邮箱>）；成员已移除时为 ID
            protocol_path (LlmUsageRequestProtocolPath): 账本的协议路径类别；`model_gateway` 为模型网关路径（`/m/`），其余为代换路径（`/p/`）
            usage_status (LlmUsageRequestUsageStatus):
            latency_ms (int): 总耗时（毫秒）
            status (LlmUsageRequestStatus):
            error_class (LlmUsageRequestErrorClass):
            status_code (int): 写给实例的 HTTP 状态码
            app (Union[Unset, LlmUsageRequestApp]): 调用方 Agent，由客户端协议推断（平台不读取请求头与正文）：anthropic → Claude Code，responses →
                Codex，
                chat → Qwen Code 等 OpenAI 兼容的 ACP Agent。代换路径的 models 等请求按供应商类型推断（anthropic → Claude Code），
                仍无法判断时省略。
            client_protocol (Union[Unset, LlmUsageRequestClientProtocol]): 客户端协议；无法判断时省略
            requested_model (Union[Unset, str]): 请求方选择的模型名（模型网关路径）
            served_model (Union[Unset, str]): 上游响应报告的实际模型名
            input_tokens (Union[Unset, int]): 新增输入 Token（不含缓存读写）；没有报告用量时省略
            output_tokens (Union[Unset, int]):
            cache_read_tokens (Union[Unset, int]): 缓存命中（读取）Token
            web_search_requests (Union[Unset, int]): 上游原生服务端网页搜索请求次数（D-076 / D-122）；没有报告或为 0 时省略
            cost_usd (Union[Unset, str]): 内部估算费用（USD，十进制字符串），不是供应商账单；未计价（没有价格、没有报告用量或代换路径）时省略 Example: 0.0276.
            tokens_per_second (Union[Unset, float]): 输出速度 = output_tokens ÷ (latency_ms − first_byte_ms) 秒；没有输出 Token
                或首字节耗时时省略
            first_byte_ms (Union[Unset, int]): 从 Gateway 收到请求到向实例写出首个字节的毫秒数；没有写出上游响应时省略
            attempt_count (Union[Unset, int]): 上游尝试数（模型网关路径）；代换路径与没有调用上游的请求省略
            failover_usage (Union[Unset, LlmFailoverUsage]): 失败切换中被替换的上游尝试（不是最后一次）的用量合计；请求行上的 Token
                与费用只是最后一次尝试的。没有被替换的尝试时省略。
     """

    request_id: str
    occurred_at: datetime.datetime
    project_id: str
    project_label: str
    user_id: str
    member_label: str
    protocol_path: LlmUsageRequestProtocolPath
    usage_status: LlmUsageRequestUsageStatus
    latency_ms: int
    status: LlmUsageRequestStatus
    error_class: LlmUsageRequestErrorClass
    status_code: int
    app: Union[Unset, LlmUsageRequestApp] = UNSET
    client_protocol: Union[Unset, LlmUsageRequestClientProtocol] = UNSET
    requested_model: Union[Unset, str] = UNSET
    served_model: Union[Unset, str] = UNSET
    input_tokens: Union[Unset, int] = UNSET
    output_tokens: Union[Unset, int] = UNSET
    cache_read_tokens: Union[Unset, int] = UNSET
    web_search_requests: Union[Unset, int] = UNSET
    cost_usd: Union[Unset, str] = UNSET
    tokens_per_second: Union[Unset, float] = UNSET
    first_byte_ms: Union[Unset, int] = UNSET
    attempt_count: Union[Unset, int] = UNSET
    failover_usage: Union[Unset, 'LlmFailoverUsage'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.llm_failover_usage import LlmFailoverUsage
        request_id = self.request_id

        occurred_at = self.occurred_at.isoformat()

        project_id = self.project_id

        project_label = self.project_label

        user_id = self.user_id

        member_label = self.member_label

        protocol_path = self.protocol_path.value

        usage_status = self.usage_status.value

        latency_ms = self.latency_ms

        status = self.status.value

        error_class = self.error_class.value

        status_code = self.status_code

        app: Union[Unset, str] = UNSET
        if not isinstance(self.app, Unset):
            app = self.app.value


        client_protocol: Union[Unset, str] = UNSET
        if not isinstance(self.client_protocol, Unset):
            client_protocol = self.client_protocol.value


        requested_model = self.requested_model

        served_model = self.served_model

        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        cache_read_tokens = self.cache_read_tokens

        web_search_requests = self.web_search_requests

        cost_usd = self.cost_usd

        tokens_per_second = self.tokens_per_second

        first_byte_ms = self.first_byte_ms

        attempt_count = self.attempt_count

        failover_usage: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.failover_usage, Unset):
            failover_usage = self.failover_usage.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "request_id": request_id,
            "occurred_at": occurred_at,
            "project_id": project_id,
            "project_label": project_label,
            "user_id": user_id,
            "member_label": member_label,
            "protocol_path": protocol_path,
            "usage_status": usage_status,
            "latency_ms": latency_ms,
            "status": status,
            "error_class": error_class,
            "status_code": status_code,
        })
        if app is not UNSET:
            field_dict["app"] = app
        if client_protocol is not UNSET:
            field_dict["client_protocol"] = client_protocol
        if requested_model is not UNSET:
            field_dict["requested_model"] = requested_model
        if served_model is not UNSET:
            field_dict["served_model"] = served_model
        if input_tokens is not UNSET:
            field_dict["input_tokens"] = input_tokens
        if output_tokens is not UNSET:
            field_dict["output_tokens"] = output_tokens
        if cache_read_tokens is not UNSET:
            field_dict["cache_read_tokens"] = cache_read_tokens
        if web_search_requests is not UNSET:
            field_dict["web_search_requests"] = web_search_requests
        if cost_usd is not UNSET:
            field_dict["cost_usd"] = cost_usd
        if tokens_per_second is not UNSET:
            field_dict["tokens_per_second"] = tokens_per_second
        if first_byte_ms is not UNSET:
            field_dict["first_byte_ms"] = first_byte_ms
        if attempt_count is not UNSET:
            field_dict["attempt_count"] = attempt_count
        if failover_usage is not UNSET:
            field_dict["failover_usage"] = failover_usage

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.llm_failover_usage import LlmFailoverUsage
        d = dict(src_dict)
        request_id = d.pop("request_id")

        occurred_at = isoparse(d.pop("occurred_at"))




        project_id = d.pop("project_id")

        project_label = d.pop("project_label")

        user_id = d.pop("user_id")

        member_label = d.pop("member_label")

        protocol_path = LlmUsageRequestProtocolPath(d.pop("protocol_path"))




        usage_status = LlmUsageRequestUsageStatus(d.pop("usage_status"))




        latency_ms = d.pop("latency_ms")

        status = LlmUsageRequestStatus(d.pop("status"))




        error_class = LlmUsageRequestErrorClass(d.pop("error_class"))




        status_code = d.pop("status_code")

        _app = d.pop("app", UNSET)
        app: Union[Unset, LlmUsageRequestApp]
        if isinstance(_app,  Unset):
            app = UNSET
        else:
            app = LlmUsageRequestApp(_app)




        _client_protocol = d.pop("client_protocol", UNSET)
        client_protocol: Union[Unset, LlmUsageRequestClientProtocol]
        if isinstance(_client_protocol,  Unset):
            client_protocol = UNSET
        else:
            client_protocol = LlmUsageRequestClientProtocol(_client_protocol)




        requested_model = d.pop("requested_model", UNSET)

        served_model = d.pop("served_model", UNSET)

        input_tokens = d.pop("input_tokens", UNSET)

        output_tokens = d.pop("output_tokens", UNSET)

        cache_read_tokens = d.pop("cache_read_tokens", UNSET)

        web_search_requests = d.pop("web_search_requests", UNSET)

        cost_usd = d.pop("cost_usd", UNSET)

        tokens_per_second = d.pop("tokens_per_second", UNSET)

        first_byte_ms = d.pop("first_byte_ms", UNSET)

        attempt_count = d.pop("attempt_count", UNSET)

        _failover_usage = d.pop("failover_usage", UNSET)
        failover_usage: Union[Unset, LlmFailoverUsage]
        if isinstance(_failover_usage,  Unset):
            failover_usage = UNSET
        else:
            failover_usage = LlmFailoverUsage.from_dict(_failover_usage)




        llm_usage_request = cls(
            request_id=request_id,
            occurred_at=occurred_at,
            project_id=project_id,
            project_label=project_label,
            user_id=user_id,
            member_label=member_label,
            protocol_path=protocol_path,
            usage_status=usage_status,
            latency_ms=latency_ms,
            status=status,
            error_class=error_class,
            status_code=status_code,
            app=app,
            client_protocol=client_protocol,
            requested_model=requested_model,
            served_model=served_model,
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            cache_read_tokens=cache_read_tokens,
            web_search_requests=web_search_requests,
            cost_usd=cost_usd,
            tokens_per_second=tokens_per_second,
            first_byte_ms=first_byte_ms,
            attempt_count=attempt_count,
            failover_usage=failover_usage,
        )


        llm_usage_request.additional_properties = d
        return llm_usage_request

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
