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

from ..models.model_gateway_connection_test_result_error_class import (
    ModelGatewayConnectionTestResultErrorClass,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayConnectionTestResult")



@_attrs_define
class ModelGatewayConnectionTestResult:
    """ 连接测试结果（只有分类与耗时，不含上游正文、地址与凭据）。

        Attributes:
            ok (bool):
            latency_ms (int): 测试耗时（毫秒）
            checked_at (datetime.datetime):
            error_class (Union[Unset, ModelGatewayConnectionTestResultErrorClass]): 失败分类，`ok` 为 `true` 时省略：`auth` 凭据被拒绝（401
                / 403）、`rate_limited` 限流或额度用尽、`upstream_http` 上游其他失败状态、
                `upstream_unreachable` 无法连接、`timeout` 超时、`bad_request` 上游拒绝探测请求、`unsupported` 插件不支持该连接、`unhealthy` 健康检查
                未通过、`disabled` 连接已停用、`no_credential` 没有可用凭据（自有供应商没有启用的账户）、`no_address` 没有可用的上游地址、
                `plugin_unavailable` Gateway 没有注册该插件、`internal` Gateway 内部错误。
     """

    ok: bool
    latency_ms: int
    checked_at: datetime.datetime
    error_class: Union[Unset, ModelGatewayConnectionTestResultErrorClass] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        latency_ms = self.latency_ms

        checked_at = self.checked_at.isoformat()

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "latency_ms": latency_ms,
            "checked_at": checked_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        latency_ms = d.pop("latency_ms")

        checked_at = isoparse(d.pop("checked_at"))




        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, ModelGatewayConnectionTestResultErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = ModelGatewayConnectionTestResultErrorClass(_error_class)




        model_gateway_connection_test_result = cls(
            ok=ok,
            latency_ms=latency_ms,
            checked_at=checked_at,
            error_class=error_class,
        )


        model_gateway_connection_test_result.additional_properties = d
        return model_gateway_connection_test_result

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
