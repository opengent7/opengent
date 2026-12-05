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

from ..models.mcp_server_test_result_error_class import McpServerTestResultErrorClass
from ..models.mcp_server_test_result_transport import McpServerTestResultTransport
from ..types import UNSET, Unset

T = TypeVar("T", bound="McpServerTestResult")



@_attrs_define
class McpServerTestResult:
    """ 远程 MCP Server 连通性测试结果（仅包含结果分类、HTTP 状态码与耗时，不含上游正文、地址或凭据）。

        Attributes:
            ok (bool):
            transport (McpServerTestResultTransport):
            latency_ms (int): 测试耗时（毫秒）
            checked_at (datetime.datetime):
            error_class (Union[Unset, McpServerTestResultErrorClass]): 失败分类，`ok` 为 `true` 时省略：`auth` 凭据被拒绝（401 /
                403）、`rate_limited` 限流（429）、`timeout` 超时、
                `upstream_unreachable` 无法连接、`upstream_http` 上游其他失败状态、`forbidden_address` 地址被红线/私网规则拦截、
                `missing_secret` 引用密钥缺失或无权使用、`internal` Gateway 内部错误。
            status_code (Union[Unset, int]): 上游返回的 HTTP 状态码（未收到上游响应时省略）
     """

    ok: bool
    transport: McpServerTestResultTransport
    latency_ms: int
    checked_at: datetime.datetime
    error_class: Union[Unset, McpServerTestResultErrorClass] = UNSET
    status_code: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        transport = self.transport.value

        latency_ms = self.latency_ms

        checked_at = self.checked_at.isoformat()

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value


        status_code = self.status_code


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "transport": transport,
            "latency_ms": latency_ms,
            "checked_at": checked_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class
        if status_code is not UNSET:
            field_dict["status_code"] = status_code

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        transport = McpServerTestResultTransport(d.pop("transport"))




        latency_ms = d.pop("latency_ms")

        checked_at = isoparse(d.pop("checked_at"))




        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, McpServerTestResultErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = McpServerTestResultErrorClass(_error_class)




        status_code = d.pop("status_code", UNSET)

        mcp_server_test_result = cls(
            ok=ok,
            transport=transport,
            latency_ms=latency_ms,
            checked_at=checked_at,
            error_class=error_class,
            status_code=status_code,
        )


        mcp_server_test_result.additional_properties = d
        return mcp_server_test_result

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
