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

T = TypeVar("T", bound="RuntimeRolloutProgress")



@_attrs_define
class RuntimeRolloutProgress:
    """ 
        Attributes:
            pending (int):
            upgrading (int):
            applied (int):
            failed (int):
            remaining_eligible (int): 尚未运行目标版本的稳定状态实例数量；canary 按当前比例筛选，包含已有进度行的候选实例
            waiting_image (Union[Unset, int]): 使用自定义镜像、等待镜像在目标版本上构建完成的实例数（不计入失败率，构建成功后继续）
     """

    pending: int
    upgrading: int
    applied: int
    failed: int
    remaining_eligible: int
    waiting_image: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        pending = self.pending

        upgrading = self.upgrading

        applied = self.applied

        failed = self.failed

        remaining_eligible = self.remaining_eligible

        waiting_image = self.waiting_image


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "pending": pending,
            "upgrading": upgrading,
            "applied": applied,
            "failed": failed,
            "remaining_eligible": remaining_eligible,
        })
        if waiting_image is not UNSET:
            field_dict["waiting_image"] = waiting_image

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        pending = d.pop("pending")

        upgrading = d.pop("upgrading")

        applied = d.pop("applied")

        failed = d.pop("failed")

        remaining_eligible = d.pop("remaining_eligible")

        waiting_image = d.pop("waiting_image", UNSET)

        runtime_rollout_progress = cls(
            pending=pending,
            upgrading=upgrading,
            applied=applied,
            failed=failed,
            remaining_eligible=remaining_eligible,
            waiting_image=waiting_image,
        )


        runtime_rollout_progress.additional_properties = d
        return runtime_rollout_progress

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
