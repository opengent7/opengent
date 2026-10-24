from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.image_policy_switches_blocked_runtime_action import (
    ImagePolicySwitchesBlockedRuntimeAction,
)
from ..models.image_policy_switches_verification_mode import (
    ImagePolicySwitchesVerificationMode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ImagePolicySwitches")



@_attrs_define
class ImagePolicySwitches:
    """ 叠加平台下限后实际执行的在线验证频率与拉黑处理

        Attributes:
            verification_mode (ImagePolicySwitchesVerificationMode):
            blocked_runtime_action (ImagePolicySwitchesBlockedRuntimeAction):
            blocked_runtime_grace_hours (int):
     """

    verification_mode: ImagePolicySwitchesVerificationMode
    blocked_runtime_action: ImagePolicySwitchesBlockedRuntimeAction
    blocked_runtime_grace_hours: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        verification_mode = self.verification_mode.value

        blocked_runtime_action = self.blocked_runtime_action.value

        blocked_runtime_grace_hours = self.blocked_runtime_grace_hours


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "verification_mode": verification_mode,
            "blocked_runtime_action": blocked_runtime_action,
            "blocked_runtime_grace_hours": blocked_runtime_grace_hours,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        verification_mode = ImagePolicySwitchesVerificationMode(d.pop("verification_mode"))




        blocked_runtime_action = ImagePolicySwitchesBlockedRuntimeAction(d.pop("blocked_runtime_action"))




        blocked_runtime_grace_hours = d.pop("blocked_runtime_grace_hours")

        image_policy_switches = cls(
            verification_mode=verification_mode,
            blocked_runtime_action=blocked_runtime_action,
            blocked_runtime_grace_hours=blocked_runtime_grace_hours,
        )


        image_policy_switches.additional_properties = d
        return image_policy_switches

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
