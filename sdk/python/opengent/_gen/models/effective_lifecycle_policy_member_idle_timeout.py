from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="EffectiveLifecyclePolicyMemberIdleTimeout")



@_attrs_define
class EffectiveLifecyclePolicyMemberIdleTimeout:
    """ 
        Attributes:
            adjustable (bool):
            min_minutes (int):
            max_minutes (int): 上限；0 表示不限（上级为"不自动休眠"）
     """

    adjustable: bool
    min_minutes: int
    max_minutes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        adjustable = self.adjustable

        min_minutes = self.min_minutes

        max_minutes = self.max_minutes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "adjustable": adjustable,
            "min_minutes": min_minutes,
            "max_minutes": max_minutes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        adjustable = d.pop("adjustable")

        min_minutes = d.pop("min_minutes")

        max_minutes = d.pop("max_minutes")

        effective_lifecycle_policy_member_idle_timeout = cls(
            adjustable=adjustable,
            min_minutes=min_minutes,
            max_minutes=max_minutes,
        )


        effective_lifecycle_policy_member_idle_timeout.additional_properties = d
        return effective_lifecycle_policy_member_idle_timeout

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
