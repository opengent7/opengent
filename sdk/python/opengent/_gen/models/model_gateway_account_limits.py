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

T = TypeVar("T", bound="ModelGatewayAccountLimits")



@_attrs_define
class ModelGatewayAccountLimits:
    """ 账户的调度限制（按账户计，同一账户被多个路由组成员引用时共用）。省略的字段使用平台配置
    `model_gateway.account_max_concurrency` / `account_max_rpm` 的值；0 表示不限。

        Attributes:
            max_concurrency (Union[Unset, int]): 同时在上游的请求数上限；超出时排队，队列满或等待超时换下一个候选
            max_rpm (Union[Unset, int]): 任意 60 秒内发往上游的请求数上限；需要等待过久时换下一个候选
     """

    max_concurrency: Union[Unset, int] = UNSET
    max_rpm: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        max_concurrency = self.max_concurrency

        max_rpm = self.max_rpm


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if max_concurrency is not UNSET:
            field_dict["max_concurrency"] = max_concurrency
        if max_rpm is not UNSET:
            field_dict["max_rpm"] = max_rpm

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        max_concurrency = d.pop("max_concurrency", UNSET)

        max_rpm = d.pop("max_rpm", UNSET)

        model_gateway_account_limits = cls(
            max_concurrency=max_concurrency,
            max_rpm=max_rpm,
        )


        model_gateway_account_limits.additional_properties = d
        return model_gateway_account_limits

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
