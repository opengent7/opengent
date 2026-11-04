from collections.abc import Mapping
from typing import (
    TYPE_CHECKING,
    Any,
    BinaryIO,
    Generator,
    Optional,
    TextIO,
    TypeVar,
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.instance_class_sandbox_level import InstanceClassSandboxLevel
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceClass")



@_attrs_define
class InstanceClass:
    """ 
        Attributes:
            id (str):
            key (str):
            name (str):
            cpu_millis (int):
            memory_bytes (int):
            disk_bytes (int):
            sandbox_level (InstanceClassSandboxLevel):
            allowed_target_types (list[str]):
            allowed_project_ids (list[str]): 可用项目；空数组表示全部项目
            default (bool):
            allow_member_ssh_targets (bool): 本规格的实例可以放到所有者自托管的 SSH 机器上，不受 `allowed_target_types` 限制；默认 false
     """

    id: str
    key: str
    name: str
    cpu_millis: int
    memory_bytes: int
    disk_bytes: int
    sandbox_level: InstanceClassSandboxLevel
    allowed_target_types: list[str]
    allowed_project_ids: list[str]
    default: bool
    allow_member_ssh_targets: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        key = self.key

        name = self.name

        cpu_millis = self.cpu_millis

        memory_bytes = self.memory_bytes

        disk_bytes = self.disk_bytes

        sandbox_level = self.sandbox_level.value

        allowed_target_types = self.allowed_target_types



        allowed_project_ids = self.allowed_project_ids



        default = self.default

        allow_member_ssh_targets = self.allow_member_ssh_targets


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "key": key,
            "name": name,
            "cpu_millis": cpu_millis,
            "memory_bytes": memory_bytes,
            "disk_bytes": disk_bytes,
            "sandbox_level": sandbox_level,
            "allowed_target_types": allowed_target_types,
            "allowed_project_ids": allowed_project_ids,
            "default": default,
            "allow_member_ssh_targets": allow_member_ssh_targets,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        key = d.pop("key")

        name = d.pop("name")

        cpu_millis = d.pop("cpu_millis")

        memory_bytes = d.pop("memory_bytes")

        disk_bytes = d.pop("disk_bytes")

        sandbox_level = InstanceClassSandboxLevel(d.pop("sandbox_level"))




        allowed_target_types = cast(list[str], d.pop("allowed_target_types"))


        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        default = d.pop("default")

        allow_member_ssh_targets = d.pop("allow_member_ssh_targets")

        instance_class = cls(
            id=id,
            key=key,
            name=name,
            cpu_millis=cpu_millis,
            memory_bytes=memory_bytes,
            disk_bytes=disk_bytes,
            sandbox_level=sandbox_level,
            allowed_target_types=allowed_target_types,
            allowed_project_ids=allowed_project_ids,
            default=default,
            allow_member_ssh_targets=allow_member_ssh_targets,
        )


        instance_class.additional_properties = d
        return instance_class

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
