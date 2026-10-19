from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="QuotaUsage")



@_attrs_define
class QuotaUsage:
    """ 
        Attributes:
            instances (int):
            running_instances (int): 占用或即将占用计算资源的实例数
            cpu_millis (int):
            memory_bytes (int):
            disk_bytes (int):
     """

    instances: int
    running_instances: int
    cpu_millis: int
    memory_bytes: int
    disk_bytes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        instances = self.instances

        running_instances = self.running_instances

        cpu_millis = self.cpu_millis

        memory_bytes = self.memory_bytes

        disk_bytes = self.disk_bytes


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "instances": instances,
            "running_instances": running_instances,
            "cpu_millis": cpu_millis,
            "memory_bytes": memory_bytes,
            "disk_bytes": disk_bytes,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        instances = d.pop("instances")

        running_instances = d.pop("running_instances")

        cpu_millis = d.pop("cpu_millis")

        memory_bytes = d.pop("memory_bytes")

        disk_bytes = d.pop("disk_bytes")

        quota_usage = cls(
            instances=instances,
            running_instances=running_instances,
            cpu_millis=cpu_millis,
            memory_bytes=memory_bytes,
            disk_bytes=disk_bytes,
        )


        quota_usage.additional_properties = d
        return quota_usage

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
