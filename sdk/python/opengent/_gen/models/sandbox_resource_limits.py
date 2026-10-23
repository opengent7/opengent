from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxResourceLimits")



@_attrs_define
class SandboxResourceLimits:
    """ 单个实例的资源上限（M7-1）：驱动声明与最近一次凭据校验读到的账号上限中逐项较严的一组；0 表示不限。规格超出上限的实例不调度到该目标（失败原因 `NO_CAPACITY`，消息写明超出的项）

        Attributes:
            max_cpu_millis (int):
            max_memory_bytes (int):
            max_disk_bytes (int):
     """

    max_cpu_millis: int
    max_memory_bytes: int
    max_disk_bytes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        max_cpu_millis = self.max_cpu_millis

        max_memory_bytes = self.max_memory_bytes

        max_disk_bytes = self.max_disk_bytes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "max_cpu_millis": max_cpu_millis,
            "max_memory_bytes": max_memory_bytes,
            "max_disk_bytes": max_disk_bytes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        max_cpu_millis = d.pop("max_cpu_millis")

        max_memory_bytes = d.pop("max_memory_bytes")

        max_disk_bytes = d.pop("max_disk_bytes")

        sandbox_resource_limits = cls(
            max_cpu_millis=max_cpu_millis,
            max_memory_bytes=max_memory_bytes,
            max_disk_bytes=max_disk_bytes,
        )


        sandbox_resource_limits.additional_properties = d
        return sandbox_resource_limits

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
