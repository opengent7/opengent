from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="UsageMetrics")



@_attrs_define
class UsageMetrics:
    """ 
        Attributes:
            instance_running_seconds (float):
            vcpu_seconds (float):
            memory_gib_seconds (float):
            storage_gib_hours (float):
            wake_count (float):
            snapshot_storage_gib_hours (float): 对象存储中快照的占用（GiB × 小时，按实例去重后的实际字节）
            image_build_seconds (float): 自定义镜像构建耗时（秒，含 Runtime 发布或拉黑触发的自动重建，与构建分钟配额的口径不同）。按 `instance` 分组时
                键为构建 ID，标签为镜像名称
            image_storage_gib_hours (float): 自定义镜像存储（新增层按 digest 去重，GiB × 小时）。按 `instance` 分组时键为镜像 ID，标签为镜像名称
     """

    instance_running_seconds: float
    vcpu_seconds: float
    memory_gib_seconds: float
    storage_gib_hours: float
    wake_count: float
    snapshot_storage_gib_hours: float
    image_build_seconds: float
    image_storage_gib_hours: float
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        instance_running_seconds = self.instance_running_seconds

        vcpu_seconds = self.vcpu_seconds

        memory_gib_seconds = self.memory_gib_seconds

        storage_gib_hours = self.storage_gib_hours

        wake_count = self.wake_count

        snapshot_storage_gib_hours = self.snapshot_storage_gib_hours

        image_build_seconds = self.image_build_seconds

        image_storage_gib_hours = self.image_storage_gib_hours


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "instance_running_seconds": instance_running_seconds,
            "vcpu_seconds": vcpu_seconds,
            "memory_gib_seconds": memory_gib_seconds,
            "storage_gib_hours": storage_gib_hours,
            "wake_count": wake_count,
            "snapshot_storage_gib_hours": snapshot_storage_gib_hours,
            "image_build_seconds": image_build_seconds,
            "image_storage_gib_hours": image_storage_gib_hours,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        instance_running_seconds = d.pop("instance_running_seconds")

        vcpu_seconds = d.pop("vcpu_seconds")

        memory_gib_seconds = d.pop("memory_gib_seconds")

        storage_gib_hours = d.pop("storage_gib_hours")

        wake_count = d.pop("wake_count")

        snapshot_storage_gib_hours = d.pop("snapshot_storage_gib_hours")

        image_build_seconds = d.pop("image_build_seconds")

        image_storage_gib_hours = d.pop("image_storage_gib_hours")

        usage_metrics = cls(
            instance_running_seconds=instance_running_seconds,
            vcpu_seconds=vcpu_seconds,
            memory_gib_seconds=memory_gib_seconds,
            storage_gib_hours=storage_gib_hours,
            wake_count=wake_count,
            snapshot_storage_gib_hours=snapshot_storage_gib_hours,
            image_build_seconds=image_build_seconds,
            image_storage_gib_hours=image_storage_gib_hours,
        )


        usage_metrics.additional_properties = d
        return usage_metrics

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
