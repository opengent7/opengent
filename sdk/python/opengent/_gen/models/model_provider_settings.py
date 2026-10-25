from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelProviderSettings")



@_attrs_define
class ModelProviderSettings:
    """ 
        Attributes:
            auto_test (bool): 记住最近一次测试结果并定期自动测试（默认 false）
            auto_test_interval_minutes (int): 自动测试的间隔（部署配置 `model_providers.auto_test_interval`，默认 360 分钟）
     """

    auto_test: bool
    auto_test_interval_minutes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        auto_test = self.auto_test

        auto_test_interval_minutes = self.auto_test_interval_minutes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "auto_test": auto_test,
            "auto_test_interval_minutes": auto_test_interval_minutes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        auto_test = d.pop("auto_test")

        auto_test_interval_minutes = d.pop("auto_test_interval_minutes")

        model_provider_settings = cls(
            auto_test=auto_test,
            auto_test_interval_minutes=auto_test_interval_minutes,
        )


        model_provider_settings.additional_properties = d
        return model_provider_settings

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
