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

from ..models.protocol_probe_result_protocol import ProtocolProbeResultProtocol
from ..types import UNSET, Unset

T = TypeVar("T", bound="ProtocolProbeResult")



@_attrs_define
class ProtocolProbeResult:
    """ 
        Attributes:
            protocol (ProtocolProbeResultProtocol):
            base_url (str):
            ok (bool):
            suggested_base_url (Union[Unset, str]): 探测成功时建议回填到表单的规范基址（可能自动补全 `/v1`）
            status_code (Union[Unset, int]):
            latency_ms (Union[Unset, int]): 仅在 `ok: true` 时返回耗时（毫秒）
            error_class (Union[Unset, str]): 失败时的脱敏错误分类（不回显上游错误正文）
            model (Union[Unset, str]): 实际用于本次探测的模型 ID
     """

    protocol: ProtocolProbeResultProtocol
    base_url: str
    ok: bool
    suggested_base_url: Union[Unset, str] = UNSET
    status_code: Union[Unset, int] = UNSET
    latency_ms: Union[Unset, int] = UNSET
    error_class: Union[Unset, str] = UNSET
    model: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        protocol = self.protocol.value

        base_url = self.base_url

        ok = self.ok

        suggested_base_url = self.suggested_base_url

        status_code = self.status_code

        latency_ms = self.latency_ms

        error_class = self.error_class

        model = self.model


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "protocol": protocol,
            "base_url": base_url,
            "ok": ok,
        })
        if suggested_base_url is not UNSET:
            field_dict["suggested_base_url"] = suggested_base_url
        if status_code is not UNSET:
            field_dict["status_code"] = status_code
        if latency_ms is not UNSET:
            field_dict["latency_ms"] = latency_ms
        if error_class is not UNSET:
            field_dict["error_class"] = error_class
        if model is not UNSET:
            field_dict["model"] = model

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        protocol = ProtocolProbeResultProtocol(d.pop("protocol"))




        base_url = d.pop("base_url")

        ok = d.pop("ok")

        suggested_base_url = d.pop("suggested_base_url", UNSET)

        status_code = d.pop("status_code", UNSET)

        latency_ms = d.pop("latency_ms", UNSET)

        error_class = d.pop("error_class", UNSET)

        model = d.pop("model", UNSET)

        protocol_probe_result = cls(
            protocol=protocol,
            base_url=base_url,
            ok=ok,
            suggested_base_url=suggested_base_url,
            status_code=status_code,
            latency_ms=latency_ms,
            error_class=error_class,
            model=model,
        )


        protocol_probe_result.additional_properties = d
        return protocol_probe_result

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
