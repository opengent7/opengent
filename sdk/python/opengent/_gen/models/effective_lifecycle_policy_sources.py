from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.effective_lifecycle_policy_sources_additional_property import (
    EffectiveLifecyclePolicySourcesAdditionalProperty,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="EffectiveLifecyclePolicySources")



@_attrs_define
class EffectiveLifecyclePolicySources:
    """ 每个字段的值来自哪一层（platform 为平台默认）

     """

    additional_properties: dict[str, EffectiveLifecyclePolicySourcesAdditionalProperty] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        
        field_dict: dict[str, Any] = {}
        for prop_name, prop in self.additional_properties.items():
            field_dict[prop_name] = prop.value


        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        effective_lifecycle_policy_sources = cls(
        )


        additional_properties = {}
        for prop_name, prop_dict in d.items():
            additional_property = EffectiveLifecyclePolicySourcesAdditionalProperty(prop_dict)



            additional_properties[prop_name] = additional_property

        effective_lifecycle_policy_sources.additional_properties = additional_properties
        return effective_lifecycle_policy_sources

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> EffectiveLifecyclePolicySourcesAdditionalProperty:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: EffectiveLifecyclePolicySourcesAdditionalProperty) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
