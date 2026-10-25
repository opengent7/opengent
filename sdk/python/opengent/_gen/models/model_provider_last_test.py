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

T = TypeVar("T", bound="ModelProviderLastTest")



@_attrs_define
class ModelProviderLastTest:
    """ 最近一次连通性测试的结果（第 233 项）：只在模型供应商设置 `auto_test` 开启且测试过时返回。不含上游正文、地址与 Key。

        Attributes:
            ok (bool):
            latency_ms (int):
            checked_at (datetime.datetime):
            automatic (bool): 由定期自动测试得到（否则为管理员手动测试）
            error_class (Union[Unset, str]): 失败分类，与 `testModelProvider` 相同；成功时省略
     """

    ok: bool
    latency_ms: int
    checked_at: datetime.datetime
    automatic: bool
    error_class: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        latency_ms = self.latency_ms

        checked_at = self.checked_at.isoformat()

        automatic = self.automatic

        error_class = self.error_class


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "latency_ms": latency_ms,
            "checked_at": checked_at,
            "automatic": automatic,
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




        automatic = d.pop("automatic")

        error_class = d.pop("error_class", UNSET)

        model_provider_last_test = cls(
            ok=ok,
            latency_ms=latency_ms,
            checked_at=checked_at,
            automatic=automatic,
            error_class=error_class,
        )


        model_provider_last_test.additional_properties = d
        return model_provider_last_test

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
