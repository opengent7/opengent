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

T = TypeVar("T", bound="ModelGatewayQuotaWindow")



@_attrs_define
class ModelGatewayQuotaWindow:
    """ 
        Attributes:
            window (str): 窗口（Sub2API 的 `5h` / `1d` / `7d` 速率窗口，或订阅的 `daily` / `weekly` / `monthly`）
            limit (Union[Unset, str]): 上限（后端原值的十进制字符串）；没有上限时省略
            used (Union[Unset, str]):
            remaining (Union[Unset, str]):
            reset_at (Union[Unset, datetime.datetime]):
     """

    window: str
    limit: Union[Unset, str] = UNSET
    used: Union[Unset, str] = UNSET
    remaining: Union[Unset, str] = UNSET
    reset_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        window = self.window

        limit = self.limit

        used = self.used

        remaining = self.remaining

        reset_at: Union[Unset, str] = UNSET
        if not isinstance(self.reset_at, Unset):
            reset_at = self.reset_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "window": window,
        })
        if limit is not UNSET:
            field_dict["limit"] = limit
        if used is not UNSET:
            field_dict["used"] = used
        if remaining is not UNSET:
            field_dict["remaining"] = remaining
        if reset_at is not UNSET:
            field_dict["reset_at"] = reset_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        window = d.pop("window")

        limit = d.pop("limit", UNSET)

        used = d.pop("used", UNSET)

        remaining = d.pop("remaining", UNSET)

        _reset_at = d.pop("reset_at", UNSET)
        reset_at: Union[Unset, datetime.datetime]
        if isinstance(_reset_at,  Unset):
            reset_at = UNSET
        else:
            reset_at = isoparse(_reset_at)




        model_gateway_quota_window = cls(
            window=window,
            limit=limit,
            used=used,
            remaining=remaining,
            reset_at=reset_at,
        )


        model_gateway_quota_window.additional_properties = d
        return model_gateway_quota_window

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
