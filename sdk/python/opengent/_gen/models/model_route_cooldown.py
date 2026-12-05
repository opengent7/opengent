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

from ..models.model_route_cooldown_by import ModelRouteCooldownBy
from ..models.model_route_cooldown_protocol import ModelRouteCooldownProtocol
from ..models.model_route_cooldown_reason import ModelRouteCooldownReason
from ..models.model_route_cooldown_scope import ModelRouteCooldownScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteCooldown")



@_attrs_define
class ModelRouteCooldown:
    """ 账户或候选当前生效的内存冷却信息（仅固定枚举与时间计数，不含上游错误正文，D-076 / D-125）。

        Attributes:
            scope (ModelRouteCooldownScope): 冷却粒度：整个账户、单后端模型或单协议（外部连接 403）
            reason (ModelRouteCooldownReason): 固定枚举错误类别
            by (ModelRouteCooldownBy): 冷却时长来源
            until (datetime.datetime):
            remaining_seconds (int):
            failures (int):
            protocol (Union[Unset, ModelRouteCooldownProtocol]): `scope=protocol` 时受影响的协议
     """

    scope: ModelRouteCooldownScope
    reason: ModelRouteCooldownReason
    by: ModelRouteCooldownBy
    until: datetime.datetime
    remaining_seconds: int
    failures: int
    protocol: Union[Unset, ModelRouteCooldownProtocol] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        scope = self.scope.value

        reason = self.reason.value

        by = self.by.value

        until = self.until.isoformat()

        remaining_seconds = self.remaining_seconds

        failures = self.failures

        protocol: Union[Unset, str] = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "scope": scope,
            "reason": reason,
            "by": by,
            "until": until,
            "remaining_seconds": remaining_seconds,
            "failures": failures,
        })
        if protocol is not UNSET:
            field_dict["protocol"] = protocol

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        scope = ModelRouteCooldownScope(d.pop("scope"))




        reason = ModelRouteCooldownReason(d.pop("reason"))




        by = ModelRouteCooldownBy(d.pop("by"))




        until = isoparse(d.pop("until"))




        remaining_seconds = d.pop("remaining_seconds")

        failures = d.pop("failures")

        _protocol = d.pop("protocol", UNSET)
        protocol: Union[Unset, ModelRouteCooldownProtocol]
        if isinstance(_protocol,  Unset):
            protocol = UNSET
        else:
            protocol = ModelRouteCooldownProtocol(_protocol)




        model_route_cooldown = cls(
            scope=scope,
            reason=reason,
            by=by,
            until=until,
            remaining_seconds=remaining_seconds,
            failures=failures,
            protocol=protocol,
        )


        model_route_cooldown.additional_properties = d
        return model_route_cooldown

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
