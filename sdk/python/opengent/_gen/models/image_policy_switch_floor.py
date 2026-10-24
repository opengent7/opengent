from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.image_policy_switch_floor_verification_min_mode import (
    ImagePolicySwitchFloorVerificationMinMode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ImagePolicySwitchFloor")



@_attrs_define
class ImagePolicySwitchFloor:
    """ 平台对租户镜像开关的限制（超级管理员在镜像构建设置中设置）

        Attributes:
            verification_min_mode (ImagePolicySwitchFloorVerificationMinMode):
            allow_blocked_runtime_stay (bool):
            blocked_runtime_max_grace_hours (int):
     """

    verification_min_mode: ImagePolicySwitchFloorVerificationMinMode
    allow_blocked_runtime_stay: bool
    blocked_runtime_max_grace_hours: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        verification_min_mode = self.verification_min_mode.value

        allow_blocked_runtime_stay = self.allow_blocked_runtime_stay

        blocked_runtime_max_grace_hours = self.blocked_runtime_max_grace_hours


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "verification_min_mode": verification_min_mode,
            "allow_blocked_runtime_stay": allow_blocked_runtime_stay,
            "blocked_runtime_max_grace_hours": blocked_runtime_max_grace_hours,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        verification_min_mode = ImagePolicySwitchFloorVerificationMinMode(d.pop("verification_min_mode"))




        allow_blocked_runtime_stay = d.pop("allow_blocked_runtime_stay")

        blocked_runtime_max_grace_hours = d.pop("blocked_runtime_max_grace_hours")

        image_policy_switch_floor = cls(
            verification_min_mode=verification_min_mode,
            allow_blocked_runtime_stay=allow_blocked_runtime_stay,
            blocked_runtime_max_grace_hours=blocked_runtime_max_grace_hours,
        )


        image_policy_switch_floor.additional_properties = d
        return image_policy_switch_floor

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
